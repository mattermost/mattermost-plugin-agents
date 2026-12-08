// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	ambientClassifierMaxPosts       = 20
	ambientClassifierMaxThreadRunes = 16000
	ambientClassifierMaxTokens      = 128
	ambientClassifierTimeout        = 20 * time.Second
	ambientClassifierAttempts       = 2
)

// ambientClassifierRetryDelay is the pause before the classifier's retry.
var ambientClassifierRetryDelay = 500 * time.Millisecond

// errAmbientDeclined marks the classifier deciding not to reply. Unlike other
// auto-reply no-ops it is a deliberate answer, so it must not trigger the
// @mention reminder for the configured agent.
var errAmbientDeclined = fmt.Errorf("ambient classifier declined: %w", ErrNoResponse)

// errAmbientClassifierFailed marks the classifier not reaching a decision:
// the provider failed or timed out, or its answer could not be read.
var errAmbientClassifierFailed = fmt.Errorf("ambient classifier failed: %w", ErrNoResponse)

// ambientClassifierJSON is the structured output schema.
type ambientClassifierJSON struct {
	ShouldReply bool `json:"should_reply"`
}

// ambientThreadPosts returns the trigger's thread oldest first, always
// including the trigger. A top-level post is its own thread, so it needs no
// fetch.
func (c *Conversations) ambientThreadPosts(trigger *model.Post) ([]*model.Post, error) {
	if trigger.RootId == "" {
		return []*model.Post{trigger}, nil
	}
	list, err := c.mmClient.GetPostThread(trigger.RootId)
	if err != nil {
		return nil, err
	}
	posts := slices.Collect(maps.Values(list.Posts))
	if _, ok := list.Posts[trigger.Id]; !ok {
		posts = append(posts, trigger)
	}
	slices.SortFunc(posts, func(a, b *model.Post) int {
		return cmp.Or(cmp.Compare(a.CreateAt, b.CreateAt), strings.Compare(a.Id, b.Id))
	})
	return posts, nil
}

// threadHasReplyFrom reports whether userID authored a reply in the thread.
// The root post is excluded so a root posted by the agent itself does not
// count as the agent having been brought in.
func threadHasReplyFrom(thread []*model.Post, userID string) bool {
	return slices.ContainsFunc(thread, func(p *model.Post) bool {
		return p.RootId != "" && p.UserId == userID
	})
}

// classifyAmbientReply returns nil only when the classifier says the agent
// should reply. Every other outcome wraps ErrNoResponse; a failed call is
// retried once and then wraps errAmbientClassifierFailed.
//
// TODO(ambient-poc): other native provider tools (web fetch, code interpreter)
// stay attached and rely on tool_choice "none". Structured-output capability
// detection, dedupe, cluster-wide rate limits, token cost caps, and
// deleted-post recheck are deferred.
// ProjectAmbientInstructions tell the ambient classifier when a project
// agent should answer an unmentioned post in its project channel. They apply
// whenever the channel's auto-reply setting has no instructions of its own.
const ProjectAmbientInstructions = `This channel is a project channel and the agent leads the project. Reply when the latest message reports progress, a blocker, a decision, a finished or new piece of work, or a milestone or date change, or otherwise says something that should update the project's board, checklist or status note. Reply when someone asks the project a question or asks for help with project work. Do not reply to casual chatter, greetings, thanks, jokes, or talk unrelated to the project.`

func ambientInstructions(bot *bots.Bot, setting *autoreply.Setting) string {
	if setting.Instructions == "" && bot.IsProjectAgent() {
		return ProjectAmbientInstructions
	}
	return setting.Instructions
}

func (c *Conversations) classifyAmbientReply(ctx context.Context, bot *bots.Bot, setting *autoreply.Setting, trigger *model.Post, postingUser *model.User, channel *model.Channel, thread []*model.Post) error {
	ctx, span := telemetry.Tracer().Start(ctx, "ambient classifier", trace.WithAttributes(
		telemetry.AgentID.String(bot.GetMMBot().UserId),
		telemetry.ChannelID.String(channel.Id),
		telemetry.PostID.String(trigger.Id),
	))
	defer span.End()
	// Only a classifier call that failed is errAmbientClassifierFailed; a
	// classifier that could not be asked declines.
	fail := func(status string, cause, kind error) error {
		span.RecordError(cause)
		span.SetStatus(codes.Error, status)
		return fmt.Errorf("ambient classifier %s: %v: %w", status, cause, kind)
	}
	// Failures an admin must be able to diagnose are logged at warn.
	warnFail := func(status string, cause, kind error) error {
		c.mmClient.LogWarn("Ambient auto-reply classifier failed: "+status, "post_id", trigger.Id, "channel_id", channel.Id, "error", cause.Error())
		return fail(status, cause, kind)
	}

	recent := model.NewPostList()
	for _, p := range newestPostsIncluding(thread, trigger, ambientClassifierMaxPosts) {
		recent.AddPost(p)
		recent.AddOrder(p.Id)
	}
	threadData, err := mmapi.GetMetadataForPosts(c.mmClient, recent)
	if err != nil {
		return warnFail("failed to load thread authors", err, ErrNoResponse)
	}

	// The posting user attributes the request so provider fallbacks are limited
	// to services that user may use; thread content must not reach others.
	llmCtx := c.contextBuilder.BuildLLMContextUserRequest(bot, postingUser, channel,
		c.contextBuilder.WithLLMContextParameters(map[string]any{
			"Instructions": ambientInstructions(bot, setting),
			"ThreadScoped": setting.Mode == autoreply.ModeAmbientThreads,
		}),
	)

	prompt, err := c.prompts.Format(prompts.PromptAmbientClassifierSystem, llmCtx)
	if err != nil {
		return warnFail("failed to format prompt", err, ErrNoResponse)
	}

	req := llm.CompletionRequest{
		Posts: []llm.Post{
			{Role: llm.PostRoleSystem, Message: prompt},
			{Role: llm.PostRoleUser, Message: wrapAmbientThreadUserMessage(formatAmbientThread(threadData, trigger.Id))},
		},
		Context:   llmCtx,
		Operation: llm.OperationAmbientClassification,
	}

	opts := []llm.LanguageModelOption{
		llm.WithJSONOutput[ambientClassifierJSON](),
		llm.WithToolsDisabled(),
		// tool_choice "none" does not reach Gemini when no function tools are
		// declared, so native web search must be omitted outright.
		llm.WithSkipNativeWebSearch(),
		llm.WithReasoningDisabled(),
		llm.WithMaxGeneratedTokens(ambientClassifierMaxTokens),
	}

	var shouldReply bool
	for attempt := 1; ; attempt++ {
		var status string
		var cause error
		shouldReply, status, cause = classifyOnce(ctx, bot, req, opts)
		if cause == nil {
			break
		}
		if ctx.Err() != nil {
			return fail(status, cause, ErrNoResponse)
		}
		if attempt == ambientClassifierAttempts {
			if status == "provider error" {
				return warnFail(status, cause, errAmbientClassifierFailed)
			}
			return fail(status, cause, errAmbientClassifierFailed)
		}
		c.mmClient.LogDebug("Ambient auto-reply classifier failed; retrying", "post_id", trigger.Id, "channel_id", channel.Id, "attempt", attempt, "error", cause.Error())
		select {
		case <-ctx.Done():
			return fail(status, ctx.Err(), ErrNoResponse)
		case <-time.After(ambientClassifierRetryDelay):
		}
	}
	span.SetAttributes(telemetry.AmbientShouldReply.Bool(shouldReply))
	if !shouldReply {
		return errAmbientDeclined
	}
	return nil
}

// classifyOnce runs one classifier call within ambientClassifierTimeout. On
// failure it returns the span status and the cause.
func classifyOnce(ctx context.Context, bot *bots.Bot, req llm.CompletionRequest, opts []llm.LanguageModelOption) (bool, string, error) {
	classifyCtx, cancel := context.WithTimeout(ctx, ambientClassifierTimeout)
	defer cancel()
	raw, err := bot.LLM().ChatCompletionNoStream(classifyCtx, req, opts...)
	if err != nil {
		return false, "provider error", llm.SanitizeProviderError(err)
	}
	shouldReply, err := parseAmbientClassifierOutput(raw)
	if err != nil {
		return false, "malformed classifier output", err
	}
	return shouldReply, "", nil
}

func wrapAmbientThreadUserMessage(formatted string) string {
	return "---- Thread Start ----\n" + formatted + "\n---- Thread End ----"
}

// newestPostsIncluding keeps the newest n posts of an oldest-first thread. If
// the trigger would fall out of that window it replaces the oldest kept post.
func newestPostsIncluding(thread []*model.Post, trigger *model.Post, n int) []*model.Post {
	if len(thread) <= n {
		return thread
	}
	newest := thread[len(thread)-n:]
	if slices.ContainsFunc(newest, func(p *model.Post) bool { return p.Id == trigger.Id }) {
		return newest
	}
	return append([]*model.Post{trigger}, newest[1:]...)
}

// formatAmbientThread formats the thread within ambientClassifierMaxThreadRunes,
// keeping the newest text. The trigger is budgeted first so it is never
// trimmed out, even when it is not the newest post; the remaining budget goes
// to the other posts newest first, and the oldest one that only partly fits
// keeps its newest runes.
func formatAmbientThread(data *mmapi.ThreadData, triggerID string) string {
	blocks := make([]string, len(data.Posts))
	for i, p := range data.Posts {
		blocks[i] = format.ThreadData(&mmapi.ThreadData{Posts: []*model.Post{p}, UsersByID: data.UsersByID})
	}

	budget := ambientClassifierMaxThreadRunes
	spend := func(i int) {
		blocks[i] = trimRunesKeepNewest(blocks[i], budget)
		budget -= utf8.RuneCountInString(blocks[i])
	}
	triggerIdx := slices.IndexFunc(data.Posts, func(p *model.Post) bool { return p.Id == triggerID })
	if triggerIdx >= 0 {
		spend(triggerIdx)
	}
	for i := range slices.Backward(blocks) {
		if i != triggerIdx {
			spend(i)
		}
	}
	return strings.Join(blocks, "")
}

func trimRunesKeepNewest(s string, maxRunes int) string {
	i := len(s)
	for n := 0; n < maxRunes && i > 0; n++ {
		_, size := utf8.DecodeLastRuneInString(s[:i])
		i -= size
	}
	return s[i:]
}

// parseAmbientClassifierOutput distinguishes a missing should_reply from false
// so a malformed answer fails closed instead of reading as a decline.
func parseAmbientClassifierOutput(raw string) (bool, error) {
	var payload struct {
		ShouldReply *bool `json:"should_reply"`
	}
	if err := json.Unmarshal([]byte(llm.StripMarkdownCodeFencing(raw)), &payload); err != nil {
		return false, errors.New("malformed JSON")
	}
	if payload.ShouldReply == nil {
		return false, errors.New("missing should_reply")
	}
	return *payload.ShouldReply, nil
}
