// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost-plugin-agents/v2/search"
	"github.com/mattermost/mattermost/server/public/model"
)

// CombinedSearchArgs represents arguments for search_posts when both semantic and keyword search are available.
type CombinedSearchArgs struct {
	Query          string `json:"query" jsonschema:"The search query,minLength=1,maxLength=4000"`
	TeamID         string `json:"team_id,omitempty" jsonschema:"Optional team ID to limit search scope,minLength=26,maxLength=26"`
	ChannelID      string `json:"channel_id,omitempty" jsonschema:"Optional channel ID to limit search to a specific channel,minLength=26,maxLength=26"`
	From           string `json:"from,omitempty" jsonschema:"Optional username — only posts from this user (keyword search only),maxLength=64"`
	In             string `json:"in,omitempty" jsonschema:"Optional channel name or ID — only posts in this channel (keyword search only),maxLength=64"`
	Before         string `json:"before,omitempty" jsonschema:"Optional date YYYY-MM-DD — only posts before this date (keyword search only)"`
	After          string `json:"after,omitempty" jsonschema:"Optional date YYYY-MM-DD — only posts after this date (keyword search only)"`
	SemanticLimit  int    `json:"semantic_limit,omitempty" jsonschema:"Max results from semantic search (default 10; max 50),minimum=1,maximum=50"`
	SemanticOffset int    `json:"semantic_offset,omitempty" jsonschema:"Offset for semantic search pagination,minimum=0"`
	KeywordLimit   int    `json:"keyword_limit,omitempty" jsonschema:"Max results from keyword search (default 10; max 100),minimum=1,maximum=100"`
	KeywordOffset  int    `json:"keyword_offset,omitempty" jsonschema:"Offset for keyword search pagination,minimum=0"`
}

// KeywordOnlySearchArgs represents arguments for search_posts when only keyword search is available.
type KeywordOnlySearchArgs struct {
	Query         string `json:"query" jsonschema:"The search query,minLength=1,maxLength=4000"`
	TeamID        string `json:"team_id,omitempty" jsonschema:"Optional team ID to limit search scope,minLength=26,maxLength=26"`
	ChannelID     string `json:"channel_id,omitempty" jsonschema:"Optional channel ID to limit search to a specific channel,minLength=26,maxLength=26"`
	From          string `json:"from,omitempty" jsonschema:"Optional username — only posts from this user,maxLength=64"`
	In            string `json:"in,omitempty" jsonschema:"Optional channel name or ID — only posts in this channel,maxLength=64"`
	Before        string `json:"before,omitempty" jsonschema:"Optional date YYYY-MM-DD — only posts before this date"`
	After         string `json:"after,omitempty" jsonschema:"Optional date YYYY-MM-DD — only posts after this date"`
	KeywordLimit  int    `json:"keyword_limit,omitempty" jsonschema:"Max results from keyword search (default 10; max 100),minimum=1,maximum=100"`
	KeywordOffset int    `json:"keyword_offset,omitempty" jsonschema:"Offset for keyword search pagination,minimum=0"`
}

// SearchUsersArgs represents arguments for the search_users tool.
type SearchUsersArgs struct {
	Term  string `json:"term" jsonschema:"Search term (username, email, first name, or last name),minLength=1,maxLength=64"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of results to return (default: 20, max: 100),minimum=1,maximum=100"`
}

// searchUsersDescription is the MCP tool metadata description for search_users.
// (The search_posts description is composed at runtime in getSearchTools because it
// varies with whether semantic search is enabled.)
const searchUsersDescription = "Search for existing users by username, email, or name. Parameters: term (required search text), limit (1-100, default 20). Returns user details including username, email, display name, and position for matching users. Example: {\"term\": \"john\", \"limit\": 5}"

// getSearchTools returns all search-related tools.
func (p *MattermostToolProvider) getSearchTools() []MCPTool {
	semanticEnabled := p.searchService != nil && p.searchService.Enabled()

	var schema *jsonschema.Schema
	var description string

	contextHint := "Results show individual matching posts — to see the full conversation around a result, use read_channel with the channel_id."

	mentionHint := "To find posts mentioning a specific person, query their username only (e.g. `john.smith`); at-mentions in posts use the username, never the display name. Do not combine username and display name (e.g. `john.smith John Smith`) in a single query — that requires all of those tokens to co-occur and will miss most posts."

	filterHint := "Optional structured filters (keyword search only): from (username), in (channel name or ID), before/after (YYYY-MM-DD date)."

	if semanticEnabled {
		schema = NewJSONSchemaForAccessMode[CombinedSearchArgs](string(p.accessMode))
		description = "Search for posts in Mattermost using both semantic (AI-powered) and keyword search. " +
			"Semantic search finds posts by meaning and does not require exact term matches. " +
			"Keyword search treats the query as a literal AND match — every whitespace-separated token must appear in the same post — so prefer short, focused queries (1-2 key terms) over long multi-word phrases. " +
			"Parameters: query (required), team_id (optional), channel_id (optional). " +
			"semantic_limit/semantic_offset control semantic results (default: 10). " +
			"keyword_limit/keyword_offset control keyword results (default: 10). " +
			"You can make separate calls with different queries optimized for each search type (e.g., a natural language query for semantic and specific keywords for keyword search). " +
			mentionHint + " " +
			filterHint + " " +
			"Returns matching posts with content, author, channel, and relevance score for semantic results. " +
			contextHint
	} else {
		schema = NewJSONSchemaForAccessMode[KeywordOnlySearchArgs](string(p.accessMode))
		description = "Search for posts in Mattermost using keyword search. " +
			"Treats the query as a literal AND match — every whitespace-separated token must appear in the same post — so prefer short, focused queries (1-2 key terms) over long multi-word phrases. " +
			"Parameters: query (required), team_id (optional), channel_id (optional). " +
			"keyword_limit/keyword_offset control results (default: 10). " +
			mentionHint + " " +
			filterHint + " " +
			"Returns matching posts with content, author, and channel. " +
			contextHint
	}

	return []MCPTool{
		{
			Name:        "search_posts",
			Description: description,
			Schema:      schema,
			Resolver:    typed("search_posts", p.toolCombinedSearch),
			ReadOnly:    true,
		},
		mcpReadTool(p, "search_users", searchUsersDescription, p.toolSearchUsers),
	}
}

// buildSearchTermWithChannel prepends an in:channelname modifier to the search query.
func buildSearchTermWithChannel(query, channelName string) string {
	return "in:" + channelName + " " + query
}

// applySearchModifiers prepends Mattermost keyword-search modifiers (from:, in:,
// before:, after:) derived from the structured filter args. The in: filter accepts
// either a channel name or a channel ID; an ID is resolved to its URL name so the
// modifier matches, and the channel's team ID is returned so the search can be
// scoped to it. Modifiers only affect the keyword search leg.
func (p *MattermostToolProvider) applySearchModifiers(ctx context.Context, client *model.Client4, term string, args CombinedSearchArgs) (string, string) {
	var modifiers []string
	inChannelTeamID := ""

	if from := strings.TrimPrefix(strings.TrimSpace(args.From), "@"); from != "" {
		modifiers = append(modifiers, "from:"+from)
	}

	if in := strings.TrimSpace(args.In); in != "" {
		channelName := in
		resolved := true
		if model.IsValidId(in) {
			if channel, _, err := client.GetChannel(ctx, in); err == nil {
				channelName = channel.Name
				inChannelTeamID = channel.TeamId
			} else {
				// A raw ID never matches the in: name filter, so skip the
				// modifier rather than silently returning zero results.
				p.logger.Warn("failed to resolve in: channel ID for search modifier", "channel_id", in, "error", err)
				resolved = false
			}
		}
		if resolved {
			modifiers = append(modifiers, "in:"+channelName)
		}
	}

	if before := strings.TrimSpace(args.Before); before != "" {
		modifiers = append(modifiers, "before:"+before)
	}
	if after := strings.TrimSpace(args.After); after != "" {
		modifiers = append(modifiers, "after:"+after)
	}

	if len(modifiers) == 0 {
		return term, inChannelTeamID
	}
	return strings.Join(modifiers, " ") + " " + term, inChannelTeamID
}

// resolveInChannelName finds the requesting user's channel named name.
// Without a team, Mattermost resolves in: names only against DMs and group
// messages, so a team channel name must be turned into an ID first. When
// several teams have a channel with that name, the returned guidance lists them
// for the model to pick one.
func resolveInChannelName(ctx context.Context, client *model.Client4, name string) (*model.Channel, string, error) {
	channels, err := channelsByName(ctx, client, name)
	if err != nil {
		return nil, "", fmt.Errorf("failed to resolve channel %q: %w", name, err)
	}

	var matches []*model.Channel
	for _, channel := range channels {
		if channel.DeleteAt == 0 && channel.Name == name {
			matches = append(matches, channel)
		}
	}

	switch len(matches) {
	case 0:
		return nil, "", fmt.Errorf("no channel named %q found among your channels; pass channel_id or team_id", name)
	case 1:
		return matches[0], "", nil
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Channel name %q matches %d channels in different teams. Retry search_posts with channel_id set to one of these:\n\n", name, len(matches))
	for _, channel := range matches {
		format.WriteChannel(&sb, format.ChannelEntry{Channel: channel, TeamID: channel.TeamId, MemberCount: -1})
	}
	return nil, sb.String(), nil
}

// channelsByName returns the caller's channels that may be named name: all of
// its own channels, or for a scoped run, which has none, the in-scope channels
// matching name.
func channelsByName(ctx context.Context, client *model.Client4, name string) ([]*model.Channel, error) {
	if runsScoped(ctx) {
		found, _, err := client.SearchAllChannelsForUser(ctx, name)
		if err != nil {
			return nil, err
		}
		channels := make([]*model.Channel, 0, len(found))
		for i := range found {
			channels = append(channels, &found[i].Channel)
		}
		return channels, nil
	}
	channels, _, err := client.GetChannelsForUserWithLastDeleteAt(ctx, "me", 0)
	return channels, err
}

// searchPostResult holds a post result with metadata for deduplication and formatting.
type searchPostResult struct {
	Post        *model.Post
	ChannelName string
	TeamName    string
	Username    string
	Score       float32 // Only set for semantic results.
	Source      string  // "semantic" or "keyword".
}

// toolCombinedSearch implements the search_posts tool.
func (p *MattermostToolProvider) toolCombinedSearch(mcpContext *MCPToolContext, args CombinedSearchArgs) (string, error) {
	if args.Query == "" {
		return "", fmt.Errorf("query cannot be empty")
	}

	if err := optionalID("team_id", args.TeamID); err != nil {
		return "", err
	}
	if err := optionalID("channel_id", args.ChannelID); err != nil {
		return "", err
	}

	if args.SemanticLimit <= 0 {
		args.SemanticLimit = 10
	}
	if args.SemanticLimit > 50 {
		args.SemanticLimit = 50
	}
	if args.SemanticOffset < 0 {
		args.SemanticOffset = 0
	}
	if args.KeywordLimit <= 0 {
		args.KeywordLimit = 10
	}
	if args.KeywordLimit > 100 {
		args.KeywordLimit = 100
	}
	if args.KeywordOffset < 0 {
		args.KeywordOffset = 0
	}

	client := mcpContext.Client
	ctx := mcpContext.Ctx

	if in := strings.TrimPrefix(strings.TrimSpace(args.In), "~"); in != "" && args.TeamID == "" && args.ChannelID == "" &&
		!model.IsValidId(in) && !strings.HasPrefix(in, "@") {
		channel, guidance, err := resolveInChannelName(ctx, client, in)
		if err != nil {
			return "", err
		}
		if guidance != "" {
			return guidance, nil
		}
		args.In = channel.Id
	}

	semanticEnabled := p.searchService != nil && p.searchService.Enabled()
	userID := ""
	if semanticEnabled {
		user, _, err := client.GetMe(ctx, "")
		if err != nil {
			return "", fmt.Errorf("failed to get current user: %w", err)
		}
		userID = user.Id
	}

	var semanticResults []searchPostResult
	var keywordResults []searchPostResult
	var semanticErr, keywordErr error
	var wg sync.WaitGroup

	if semanticEnabled {
		wg.Go(func() {
			semanticResults, semanticErr = p.executeSemanticSearch(ctx, client, args, userID, mcpContext)
		})
	}

	wg.Go(func() {
		keywordResults, keywordErr = p.executeKeywordSearch(ctx, client, args, mcpContext)
	})

	wg.Wait()

	if semanticErr != nil {
		p.logger.Warn("semantic search failed", "error", semanticErr)
	}
	if keywordErr != nil {
		p.logger.Warn("keyword search failed", "error", keywordErr)
	}

	if keywordErr != nil && (!semanticEnabled || semanticErr != nil) {
		if semanticEnabled {
			return "", fmt.Errorf("both search methods failed: semantic: %v, keyword: %v", semanticErr, keywordErr)
		}
		return "", fmt.Errorf("keyword search failed: %v", keywordErr)
	}

	if mcpContext != nil && !mcpContext.sourceChannelsSet {
		mcpContext.recordSourceChannels()
	}

	return p.formatCombinedResults(args.Query, semanticResults, keywordResults, semanticEnabled, args.ChannelID)
}

// executeSemanticSearch runs the semantic search and returns enriched results.
func (p *MattermostToolProvider) executeSemanticSearch(ctx context.Context, client *model.Client4, args CombinedSearchArgs, userID string, mcpContext *MCPToolContext) ([]searchPostResult, error) {
	opts := search.Options{
		Limit:     args.SemanticLimit,
		Offset:    args.SemanticOffset,
		TeamID:    args.TeamID,
		ChannelID: args.ChannelID,
		UserID:    userID,
	}

	results, err := p.searchService.Search(ctx, args.Query, opts)
	if err != nil {
		return nil, err
	}

	channelTeamCache := make(map[string]string)
	for _, r := range results {
		if _, exists := channelTeamCache[r.ChannelID]; exists {
			continue
		}

		channel, _, chErr := client.GetChannel(ctx, r.ChannelID)
		if chErr == nil && channel != nil {
			mcpContext.recordSourceChannels(channel)
			if channel.TeamId != "" {
				team, _, teamErr := client.GetTeam(ctx, channel.TeamId, "")
				if teamErr == nil {
					channelTeamCache[r.ChannelID] = team.DisplayName
					continue
				}
			}
		} else {
			mcpContext.recordSourceChannels(&model.Channel{Id: r.ChannelID})
		}

		channelTeamCache[r.ChannelID] = ""
	}

	postResults := make([]searchPostResult, 0, len(results))
	for _, r := range results {
		postResults = append(postResults, searchPostResult{
			Post: &model.Post{
				Id:        r.PostID,
				ChannelId: r.ChannelID,
				UserId:    r.UserID,
				Message:   r.Content,
				CreateAt:  r.CreateAt,
			},
			ChannelName: r.ChannelName,
			TeamName:    channelTeamCache[r.ChannelID],
			Username:    r.Username,
			Score:       r.Score,
			Source:      "semantic",
		})
	}

	return postResults, nil
}

// executeKeywordSearch runs the Mattermost keyword search and returns enriched results.
func (p *MattermostToolProvider) executeKeywordSearch(ctx context.Context, client *model.Client4, args CombinedSearchArgs, mcpContext *MCPToolContext) ([]searchPostResult, error) {
	searchTerm := args.Query
	teamID := args.TeamID

	channelCache := make(map[string]*model.Channel)
	teamCache := make(map[string]*model.Team)
	userCache := make(map[string]*model.User)

	if args.ChannelID != "" {
		channel, _, chErr := client.GetChannel(ctx, args.ChannelID)
		if chErr != nil {
			return nil, fmt.Errorf("error fetching channel %s: %w", args.ChannelID, chErr)
		}

		searchTerm = buildSearchTermWithChannel(searchTerm, channel.Name)
		channelCache[args.ChannelID] = channel
		if teamID != "" && teamID != channel.TeamId {
			return nil, fmt.Errorf("channel %s belongs to team %s, not %s", args.ChannelID, channel.TeamId, teamID)
		}
		teamID = channel.TeamId
	}

	// Prepend structured search modifiers (Mattermost search grammar). These
	// constrain the keyword leg only; semantic search ignores them.
	searchTerm, inChannelTeamID := p.applySearchModifiers(ctx, client, searchTerm, args)
	if teamID == "" {
		teamID = inChannelTeamID
	}

	searchResults, _, err := client.SearchPosts(ctx, teamID, searchTerm, false)
	if err != nil {
		return nil, err
	}

	posts := make([]*model.Post, 0, len(searchResults.Posts))
	for _, post := range searchResults.Posts {
		if args.ChannelID != "" && post.ChannelId != args.ChannelID {
			continue
		}
		posts = append(posts, post)
	}

	if len(posts) == 0 {
		return nil, nil
	}

	slices.SortFunc(posts, func(a, b *model.Post) int {
		return cmp.Or(cmp.Compare(b.CreateAt, a.CreateAt), cmp.Compare(b.Id, a.Id))
	})

	if args.KeywordOffset > 0 && args.KeywordOffset < len(posts) {
		posts = posts[args.KeywordOffset:]
	} else if args.KeywordOffset >= len(posts) {
		return nil, nil
	}

	if len(posts) > args.KeywordLimit {
		posts = posts[:args.KeywordLimit]
	}

	for _, post := range posts {
		if _, exists := channelCache[post.ChannelId]; !exists {
			channel, _, chErr := client.GetChannel(ctx, post.ChannelId)
			if chErr == nil {
				channelCache[post.ChannelId] = channel
			} else {
				channelCache[post.ChannelId] = nil
			}
		}

		if channel := channelCache[post.ChannelId]; channel != nil && channel.TeamId != "" {
			if _, exists := teamCache[channel.TeamId]; !exists {
				team, _, teamErr := client.GetTeam(ctx, channel.TeamId, "")
				if teamErr == nil {
					teamCache[channel.TeamId] = team
				} else {
					teamCache[channel.TeamId] = nil
				}
			}
		}

		if _, exists := userCache[post.UserId]; !exists {
			user, _, userErr := client.GetUser(ctx, post.UserId, "")
			if userErr == nil {
				userCache[post.UserId] = user
			} else {
				p.logger.Warn("failed to get user for post", "user_id", post.UserId, "error", userErr)
				userCache[post.UserId] = nil
			}
		}
	}

	for id, channel := range channelCache {
		if channel != nil {
			mcpContext.recordSourceChannels(channel)
		} else {
			mcpContext.recordSourceChannels(&model.Channel{Id: id})
		}
	}

	postResults := make([]searchPostResult, 0, len(posts))
	for _, post := range posts {
		result := searchPostResult{
			Post:   post,
			Source: "keyword",
		}

		if channel := channelCache[post.ChannelId]; channel != nil {
			switch channel.Type {
			case model.ChannelTypeDirect:
				result.ChannelName = "Direct Message"
			case model.ChannelTypeGroup:
				result.ChannelName = "Group Message"
			default:
				result.ChannelName = channel.DisplayName
			}

			if team := teamCache[channel.TeamId]; team != nil {
				result.TeamName = team.DisplayName
			}
		}

		if user := userCache[post.UserId]; user != nil {
			result.Username = user.Username
		}

		postResults = append(postResults, result)
	}

	return postResults, nil
}

// formatCombinedResults formats the combined search results into a readable string.
func (p *MattermostToolProvider) formatCombinedResults(query string, semanticResults, keywordResults []searchPostResult, semanticEnabled bool, channelIDFilter string) (string, error) {
	// Deduplicate: if a post appears in both, keep it in semantic only, carrying
	// over metadata/FileIds from the keyword post since semantic results come
	// from the vector index without hydrated post metadata.
	keywordByID := make(map[string]*model.Post, len(keywordResults))
	for _, r := range keywordResults {
		if r.Post != nil {
			keywordByID[r.Post.Id] = r.Post
		}
	}

	seenPostIDs := make(map[string]bool, len(semanticResults))
	mergedSemantic := make([]searchPostResult, len(semanticResults))
	for i, r := range semanticResults {
		seenPostIDs[r.Post.Id] = true
		if kw, ok := keywordByID[r.Post.Id]; ok && r.Post != nil {
			if (r.Post.Metadata == nil && kw.Metadata != nil) || (len(r.Post.FileIds) == 0 && len(kw.FileIds) > 0) {
				cloned := r.Post.Clone()
				if cloned.Metadata == nil {
					cloned.Metadata = kw.Metadata
				}
				if len(cloned.FileIds) == 0 {
					cloned.FileIds = kw.FileIds
				}
				r.Post = cloned
			}
		}
		mergedSemantic[i] = r
	}

	dedupedKeywordResults := make([]searchPostResult, 0, len(keywordResults))
	for _, r := range keywordResults {
		if !seenPostIDs[r.Post.Id] {
			dedupedKeywordResults = append(dedupedKeywordResults, r)
		}
	}

	totalSemantic := len(mergedSemantic)
	totalKeyword := len(dedupedKeywordResults)
	total := totalSemantic + totalKeyword

	if total == 0 {
		terms := strings.Fields(query)
		if len(terms) > 2 {
			return fmt.Sprintf("No posts found for %q (%d terms). All terms must appear in a single post — try fewer terms (1-2).", query, len(terms)), nil
		}
		return fmt.Sprintf("No posts found for %q.", query), nil
	}

	var result strings.Builder

	noun := "results"
	if total == 1 {
		noun = "result"
	}
	if semanticEnabled {
		fmt.Fprintf(&result, "Found %d %s for \"%s\" (%d semantic, %d keyword):\n", total, noun, query, totalSemantic, totalKeyword)
	} else {
		fmt.Fprintf(&result, "Found %d %s for \"%s\":\n", total, noun, query)
	}

	if channelIDFilter != "" {
		fmt.Fprintf(&result, "Channel ID filter: %s\n", channelIDFilter)
	}

	if semanticEnabled && totalSemantic > 0 {
		result.WriteString("\n## Semantic Search Results\n\n")
		for i, r := range mergedSemantic {
			p.formatSingleResult(&result, i+1, r, true, channelIDFilter)
		}
	}

	if totalKeyword > 0 {
		if semanticEnabled {
			result.WriteString("\n## Keyword Search Results\n\n")
		} else {
			result.WriteString("\n")
		}
		for i, r := range dedupedKeywordResults {
			p.formatSingleResult(&result, i+1, r, false, channelIDFilter)
		}
	}

	return result.String(), nil
}

// formatSingleResult formats a single search result.
func (p *MattermostToolProvider) formatSingleResult(result *strings.Builder, index int, r searchPostResult, includeScore bool, channelIDFilter string) {
	var score float32
	if includeScore {
		score = r.Score
	}
	username := r.Username
	if username != "" {
		username = "@" + username
	}
	format.WritePost(result, format.PostEntry{
		HeaderLabel: fmt.Sprintf("Result %d", index),
		Username:    username,
		Score:       score,
		Post:        r.Post,
		ChannelName: r.ChannelName,
		TeamName:    r.TeamName,
		ShowChannel: channelIDFilter == "",
	})
}

// toolSearchUsers implements the search_users tool.
func (p *MattermostToolProvider) toolSearchUsers(mcpContext *MCPToolContext, args SearchUsersArgs) (string, error) {
	if args.Term == "" {
		return "", fmt.Errorf("search term cannot be empty")
	}

	if args.Limit <= 0 {
		args.Limit = 20
	}
	if args.Limit > 100 {
		args.Limit = 100
	}

	client := mcpContext.Client
	ctx := mcpContext.Ctx

	searchOptions := &model.UserSearch{
		Term:          args.Term,
		Limit:         args.Limit,
		AllowInactive: false,
		WithoutTeam:   false,
	}

	users, _, err := client.SearchUsers(ctx, searchOptions)
	if err != nil {
		return "", fmt.Errorf("error searching users: %w", err)
	}

	if len(users) == 0 {
		return "no users found matching the search criteria", nil
	}

	var result strings.Builder
	fmt.Fprintf(&result, "Found %d users matching '%s':\n\n", len(users), args.Term)

	for i, user := range users {
		format.WriteUser(&result, format.UserEntry{
			HeaderLabel: fmt.Sprintf("User %d", i+1),
			User:        user,
		})
	}

	return result.String(), nil
}
