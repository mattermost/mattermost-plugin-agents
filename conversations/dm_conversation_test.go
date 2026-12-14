// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

// --- In-memory fake conversation store ------------------------------------

type fakeConvStore struct {
	mu            sync.Mutex
	conversations map[string]*store.Conversation
	turns         map[string][]store.Turn // keyed by conversationID
	allTurns      map[string]*store.Turn  // keyed by turn ID
	lookupErr     error
	// titleSet, when set, receives the result of each SetConversationTitleIfUnset.
	titleSet chan bool
}

func newFakeConvStore() *fakeConvStore {
	return &fakeConvStore{
		conversations: make(map[string]*store.Conversation),
		turns:         make(map[string][]store.Turn),
		allTurns:      make(map[string]*store.Turn),
	}
}

func (s *fakeConvStore) CreateConversation(conv *store.Conversation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if conv.RootPostID != nil {
		for _, existing := range s.conversations {
			if existing.RootPostID != nil && *existing.RootPostID == *conv.RootPostID &&
				existing.BotID == conv.BotID && existing.UserID == conv.UserID && existing.DeleteAt == 0 {
				return store.ErrConversationConflict
			}
		}
	}
	c := *conv
	s.conversations[conv.ID] = &c
	return nil
}

func (s *fakeConvStore) GetConversation(id string) (*store.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.conversations[id]
	if !ok || conv.DeleteAt != 0 {
		return nil, store.ErrConversationNotFound
	}
	c := *conv
	return &c, nil
}

func (s *fakeConvStore) GetConversationByThreadBotUser(rootPostID, botID, userID string) (*store.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	for _, conv := range s.conversations {
		if conv.RootPostID != nil && *conv.RootPostID == rootPostID &&
			conv.BotID == botID && conv.UserID == userID && conv.DeleteAt == 0 {
			c := *conv
			return &c, nil
		}
	}
	return nil, store.ErrConversationNotFound
}

func (s *fakeConvStore) GetConversationIncludingArchived(id string) (*store.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.conversations[id]
	if !ok {
		return nil, store.ErrConversationNotFound
	}
	c := *conv
	return &c, nil
}

func (s *fakeConvStore) GetLatestConversationByThreadBotUser(rootPostID, botID, userID string) (*store.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	var latest *store.Conversation
	for _, conv := range s.conversations {
		if conv.RootPostID == nil || *conv.RootPostID != rootPostID || conv.BotID != botID || conv.UserID != userID {
			continue
		}
		if conv.DeleteAt == 0 {
			latest = conv
			break
		}
		if latest == nil || conv.DeleteAt > latest.DeleteAt {
			latest = conv
		}
	}
	if latest == nil {
		return nil, store.ErrConversationNotFound
	}
	c := *latest
	return &c, nil
}

func (s *fakeConvStore) RestoreConversation(id string, archivedAt int64) (*store.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.conversations[id]
	if !ok || conv.DeleteAt == 0 || conv.DeleteAt != archivedAt {
		return nil, store.ErrConversationNotFound
	}
	for _, other := range s.conversations {
		if other.ID != id && other.DeleteAt == 0 && other.RootPostID != nil && conv.RootPostID != nil &&
			*other.RootPostID == *conv.RootPostID && other.BotID == conv.BotID && other.UserID == conv.UserID {
			return nil, store.ErrConversationConflict
		}
	}
	conv.DeleteAt = 0
	c := *conv
	return &c, nil
}

// archive marks a conversation archived, as POST /conversations/:id/archive does.
func (s *fakeConvStore) archive(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conversations[id].DeleteAt = model.GetMillis()
}

// deleteAt reports a conversation's DeleteAt, archived or not.
func (s *fakeConvStore) deleteAt(id string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conversations[id].DeleteAt
}

func (s *fakeConvStore) RenameConversation(id, title string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.conversations[id]
	if !ok || conv.DeleteAt != 0 {
		return false, nil
	}
	conv.Title = title
	return true, nil
}

func (s *fakeConvStore) SetConversationTitleIfUnset(id, title string) (bool, error) {
	s.mu.Lock()
	conv, ok := s.conversations[id]
	updated := ok && conv.Title == "" && conv.DeleteAt == 0
	if updated {
		conv.Title = title
	}
	titleSet := s.titleSet
	s.mu.Unlock()
	if titleSet != nil {
		titleSet <- updated
	}
	return updated, nil
}

func (s *fakeConvStore) UpdateConversationRootPostID(id string, rootPostID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.conversations[id]
	if !ok {
		return store.ErrConversationNotFound
	}
	conv.RootPostID = &rootPostID
	return nil
}

func (s *fakeConvStore) GetConversationByRootPostAndUser(rootPostID, userID string) (*store.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conv := range s.conversations {
		if conv.RootPostID != nil && *conv.RootPostID == rootPostID && conv.UserID == userID && conv.DeleteAt == 0 {
			cp := *conv
			return &cp, nil
		}
	}
	return nil, store.ErrConversationNotFound
}

func (s *fakeConvStore) UpdateConversationPluginContext(id string, pluginContext *store.PluginConversationContext) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.conversations[id]
	if !ok || conv.DeleteAt != 0 {
		return store.ErrConversationNotFound
	}
	conv.PluginContext = pluginContext
	return nil
}

func (s *fakeConvStore) UpdateConversationSystemPrompt(id, systemPrompt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.conversations[id]
	if !ok {
		return store.ErrConversationNotFound
	}
	conv.SystemPrompt = systemPrompt
	return nil
}

func (s *fakeConvStore) CreateTurn(turn *store.Turn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := *turn
	s.turns[turn.ConversationID] = append(s.turns[turn.ConversationID], t)
	s.allTurns[turn.ID] = &t
	return nil
}

func (s *fakeConvStore) CreateTurnAutoSequence(turn *store.Turn) error {
	maxSeq, _ := s.GetMaxSequenceForConversation(turn.ConversationID)
	turn.Sequence = maxSeq + 1
	return s.CreateTurn(turn)
}

func (s *fakeConvStore) GetTurnsForConversation(conversationID string) ([]store.Turn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	turns := s.turns[conversationID]
	result := make([]store.Turn, len(turns))
	copy(result, turns)
	return result, nil
}

func (s *fakeConvStore) UpdateTurnContent(id string, content json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateTurnContentLocked(id, content)
}

func (s *fakeConvStore) CompareAndSwapTurnContent(id string, expected, content json.RawMessage) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.allTurns[id]
	if !ok || !jsonContentEqual(t.Content, expected) {
		return false, nil
	}
	return true, s.updateTurnContentLocked(id, content)
}

// jsonContentEqual mirrors the store's JSONB comparison.
func jsonContentEqual(a, b json.RawMessage) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

func (s *fakeConvStore) CompareAndSwapTurnContentAndStatus(id string, expectedContent json.RawMessage, expectedStatus string, content json.RawMessage, status string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.allTurns[id]
	if !ok || t.Status != expectedStatus || !jsonContentEqual(t.Content, expectedContent) {
		return false, nil
	}
	s.setTurnStatusLocked(id, status)
	return true, s.updateTurnContentLocked(id, content)
}

func (s *fakeConvStore) TouchStreamingTurn(id string) (bool, error) {
	return s.TransitionTurnStatus(id, store.TurnStatusStreaming, store.TurnStatusStreaming)
}

func (s *fakeConvStore) TransitionTurnStatus(id, from, to string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.allTurns[id]
	if !ok || t.Status != from {
		return false, nil
	}
	s.setTurnStatusLocked(id, to)
	return true, nil
}

func (s *fakeConvStore) setTurnStatusLocked(id, status string) {
	if t, ok := s.allTurns[id]; ok {
		t.Status = status
	}
	for convID, turns := range s.turns {
		for i := range turns {
			if turns[i].ID == id {
				s.turns[convID][i].Status = status
			}
		}
	}
}

func (s *fakeConvStore) updateTurnContentLocked(id string, content json.RawMessage) error {
	t, ok := s.allTurns[id]
	if !ok {
		return fmt.Errorf("turn %s not found", id)
	}
	t.Content = content
	for convID, turns := range s.turns {
		for i := range turns {
			if turns[i].ID == id {
				s.turns[convID][i].Content = content
			}
		}
	}
	return nil
}

func (s *fakeConvStore) GetTurnByPostID(postID string) (*store.Turn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.allTurns {
		if t.PostID != nil && *t.PostID == postID {
			c := *t
			return &c, nil
		}
	}
	return nil, nil
}

func (s *fakeConvStore) UpdateTurnPostID(id string, postID *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.allTurns[id]
	if !ok {
		return fmt.Errorf("turn %s not found", id)
	}
	t.PostID = postID
	for convID, turns := range s.turns {
		for i := range turns {
			if turns[i].ID == id {
				s.turns[convID][i].PostID = postID
			}
		}
	}
	return nil
}

func (s *fakeConvStore) DeleteResponseTurns(conversationID, postID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	turns := s.turns[conversationID]

	anchorSeq := -1
	for _, t := range turns {
		if t.Role == "assistant" && t.PostID != nil && *t.PostID == postID {
			anchorSeq = t.Sequence
			break
		}
	}
	if anchorSeq < 0 {
		return nil
	}
	userSeq := 0
	for _, turn := range slices.Backward(turns) {
		if turn.Role == "user" && turn.Sequence < anchorSeq {
			userSeq = turn.Sequence
			break
		}
	}

	keep := turns[:0]
	for _, t := range turns {
		if t.Sequence > userSeq && t.Sequence <= anchorSeq {
			delete(s.allTurns, t.ID)
			continue
		}
		keep = append(keep, t)
	}
	s.turns[conversationID] = keep
	return nil
}

func (s *fakeConvStore) UpdateTurnTokens(id string, tokensIn, tokensOut int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.allTurns[id]
	if !ok {
		return fmt.Errorf("turn %s not found", id)
	}
	t.TokensIn = tokensIn
	t.TokensOut = tokensOut
	for convID, turns := range s.turns {
		for i := range turns {
			if turns[i].ID == id {
				s.turns[convID][i].TokensIn = tokensIn
				s.turns[convID][i].TokensOut = tokensOut
			}
		}
	}
	return nil
}

func (s *fakeConvStore) GetMaxSequenceForConversation(conversationID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	turns := s.turns[conversationID]
	maxSeq := 0
	for _, t := range turns {
		if t.Sequence > maxSeq {
			maxSeq = t.Sequence
		}
	}
	return maxSeq, nil
}

// getConv is a test helper to retrieve a conversation by ID.
func (s *fakeConvStore) getConv(id string) *store.Conversation {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.conversations[id]
	if !ok {
		return nil
	}
	cp := *c
	return &cp
}

// snapshot copies every conversation and turn the store holds.
func (s *fakeConvStore) snapshot() (map[string]store.Conversation, map[string][]store.Turn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	convs := make(map[string]store.Conversation, len(s.conversations))
	for id, conv := range s.conversations {
		convs[id] = *conv
	}
	turns := make(map[string][]store.Turn, len(s.turns))
	for id, convTurns := range s.turns {
		turns[id] = slices.Clone(convTurns)
	}
	return convs, turns
}

// turnsFor is a test helper to retrieve turns for a conversation.
func (s *fakeConvStore) turnsFor(convID string) []store.Turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	turns := s.turns[convID]
	result := make([]store.Turn, len(turns))
	copy(result, turns)
	return result
}

// --- Fake LLM that records requests and returns canned streams -------------

type dmTestLLM struct {
	mu        sync.Mutex
	responses []*llm.TextStreamResult
	callIdx   int
	requests  []llm.CompletionRequest
	onChat    func()
	// callTraces records the trace each call ran under, in call order.
	callTraces []trace.TraceID
	// titleDone, when set, is signaled after each title ChatCompletionNoStream.
	titleDone chan struct{}
	// onTitle, when set, runs during each title ChatCompletionNoStream.
	onTitle func()

	noStreamResponseByOp map[string]string
	noStreamErrByOp      map[string]error
	// lastNoStreamReq and lastNoStreamCfg record the latest classifier call only,
	// so asynchronous title generation cannot overwrite them.
	lastNoStreamReq llm.CompletionRequest
	lastNoStreamCfg llm.LanguageModelConfig
	classifierCalls int
}

func newDMTestLLM(responses ...*llm.TextStreamResult) *dmTestLLM {
	return &dmTestLLM{responses: responses}
}

func (f *dmTestLLM) ChatCompletion(ctx context.Context, request llm.CompletionRequest, opts ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, request)
	f.callTraces = append(f.callTraces, trace.SpanContextFromContext(ctx).TraceID())
	if f.onChat != nil {
		f.onChat()
	}
	if f.callIdx >= len(f.responses) {
		return nil, fmt.Errorf("no more responses configured")
	}
	resp := f.responses[f.callIdx]
	f.callIdx++
	return resp, nil
}

func (f *dmTestLLM) ChatCompletionNoStream(ctx context.Context, request llm.CompletionRequest, opts ...llm.LanguageModelOption) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	var cfg llm.LanguageModelConfig
	for _, opt := range opts {
		opt(&cfg)
	}

	isClassifier := request.Operation == llm.OperationAmbientClassification
	f.mu.Lock()
	f.callTraces = append(f.callTraces, trace.SpanContextFromContext(ctx).TraceID())
	if isClassifier {
		f.lastNoStreamReq = request
		f.lastNoStreamCfg = cfg
		f.classifierCalls++
	}
	opErr := f.noStreamErrByOp[request.Operation]
	resp, hasResp := f.noStreamResponseByOp[request.Operation]
	done := f.titleDone
	onTitle := f.onTitle
	f.mu.Unlock()

	if opErr != nil {
		return "", opErr
	}
	if hasResp {
		return resp, nil
	}
	if isClassifier {
		return "", fmt.Errorf("no classifier response configured")
	}
	if onTitle != nil {
		onTitle()
	}
	if done != nil {
		done <- struct{}{}
	}
	return "Test Title", nil
}

func (f *dmTestLLM) CountTokens(_ context.Context, _ llm.CompletionRequest, _ ...llm.LanguageModelOption) (int, error) {
	return 0, llm.ErrUnsupportedTokenCount
}
func (f *dmTestLLM) InputTokenLimit() int  { return 100000 }
func (f *dmTestLLM) OutputTokenLimit() int { return 8192 }

// dmMakeTextStream creates a TextStreamResult that emits the given text and closes.
func dmMakeTextStream(text string) *llm.TextStreamResult {
	ch := make(chan llm.TextStreamEvent, 3)
	go func() {
		defer close(ch)
		ch <- llm.TextStreamEvent{Type: llm.EventTypeText, Value: text}
		ch <- llm.TextStreamEvent{Type: llm.EventTypeEnd}
	}()
	return &llm.TextStreamResult{Stream: ch}
}

// dmMakeToolCallStream creates a TextStreamResult that emits tool calls and closes.
func dmMakeToolCallStream(toolCalls []llm.ToolCall) *llm.TextStreamResult {
	ch := make(chan llm.TextStreamEvent, 3)
	go func() {
		defer close(ch)
		ch <- llm.TextStreamEvent{Type: llm.EventTypeToolCalls, Value: toolCalls}
		ch <- llm.TextStreamEvent{Type: llm.EventTypeEnd}
	}()
	return &llm.TextStreamResult{Stream: ch}
}

// --- Fake policy checker ---------------------------------------------------

type dmPolicyChecker struct {
	policies map[string]string // key: "origin:name", value: policy string
}

func newDMPolicyChecker() *dmPolicyChecker {
	return &dmPolicyChecker{policies: make(map[string]string)}
}

func (f *dmPolicyChecker) setAutoRun(origin, name string) {
	f.setPolicy(origin, name, mcp.ToolPolicyAutoRunInDM)
}

func (f *dmPolicyChecker) setPolicy(origin, name, policy string) {
	f.policies[origin+":"+name] = policy
}

func (f *dmPolicyChecker) GetToolPolicy(serverBaseURL, toolName string) (string, bool) {
	key := serverBaseURL + ":" + toolName
	p, ok := f.policies[key]
	if !ok {
		return "ask", false
	}
	return p, true
}

// --- DM test environment ---------------------------------------------------

type dmTestEnv struct {
	convStore     *fakeConvStore
	convService   *conversation.Service
	conversations *conversations.Conversations
	fakeLLM       *dmTestLLM
	policyChecker *dmPolicyChecker
	streamService *fakeStreamingService
	mockAPI       *plugintest.API
	mmClient      *fakeMMClient
	mcpMgr        *testMCPClientManager
	botService    *bots.MMBots
	botID         string
	userID        string
	channelID     string
	channel       *model.Channel
	user          *model.User
}

func setupDMTestEnv(t *testing.T, llmResponses ...*llm.TextStreamResult) *dmTestEnv {
	t.Helper()

	const (
		botID     = "bot1"
		botUserID = "bot1"
		// Well-formed 26-char ID: the agent access gate denies a user ID no
		// policy can be evaluated against, so the DM never reaches the LLM.
		userID    = "user12345678901234567890ab"
		channelID = "dm_channel"
		teamID    = "team1"
	)

	mockAPI := &plugintest.API{}
	client := pluginapi.NewClient(mockAPI, nil)
	licenseChecker := enterprise.NewLicenseChecker(client)

	siteName := "Test"
	defaultLocale := "en"
	mockAPI.On("GetConfig").Return(&model.Config{
		TeamSettings: model.TeamSettings{SiteName: &siteName},
		LocalizationSettings: model.LocalizationSettings{
			DefaultServerLocale: &defaultLocale,
		},
	}).Maybe()
	mockAPI.On("GetLicense").Return(&model.License{SkuShortName: "advanced"}).Maybe()
	mockAPI.On("GetTeam", teamID).Return(&model.Team{Id: teamID, Name: "test"}, nil).Maybe()

	botsService := bots.New(mockAPI, client, licenseChecker, nil, nil, newPassthroughAccessChecker(), &http.Client{}, nil)

	fLLM := newDMTestLLM(llmResponses...)

	// Register a bot so it can be retrieved
	mockAPI.On("GetUser", botUserID).Return(&model.User{
		Id:       botUserID,
		Username: "ai",
		IsBot:    true,
	}, nil).Maybe()
	mockAPI.On("GetBotUsers").Return(nil, nil).Maybe()

	channel := &model.Channel{
		Id:   channelID,
		Type: model.ChannelTypeDirect,
		Name: botUserID + "__" + userID,
	}
	user := &model.User{Id: userID, Username: "testuser", Locale: "en"}
	mmClient := &fakeMMClient{
		users: map[string]*model.User{
			userID: user,
		},
		channels: map[string]*model.Channel{
			channelID: channel,
		},
		kv:              make(map[string]any),
		allowCreatePost: true,
	}

	i18nBundle := i18n.Init()
	promptsManager, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(t, err)

	streamSvc := &fakeStreamingService{}
	policyChecker := newDMPolicyChecker()

	// Create the context builder with minimal setup
	tp := &testToolProvider{tools: nil}
	mcpMgr := &testMCPClientManager{}
	contextBuilder := llmcontext.NewLLMContextBuilder(client, tp, mcpMgr, nil)

	convFakeStore := newFakeConvStore()
	convSvc := conversation.NewService(convFakeStore, promptsManager, mmClient, botsService)
	botsService.SetBotsForTesting([]*bots.Bot{
		bots.NewBot(
			llm.BotConfig{
				ID:                    botID,
				Name:                  "ai",
				DisplayName:           "AI",
				AutoEnableNewMCPTools: true,
				MCPDynamicToolLoading: true,
			},
			llm.ServiceConfig{DefaultModel: "test-model", Type: llm.ServiceTypeOpenAI},
			&model.Bot{UserId: botUserID, Username: "ai", DisplayName: "AI"},
			fLLM,
		),
	})

	convs := conversations.New(
		promptsManager,
		mmClient,
		streamSvc,
		contextBuilder,
		botsService,
		nil, // db
		licenseChecker,
		i18nBundle,
		&testToolCallingConfig{},
		policyChecker,
	)
	convs.SetConversationService(convSvc)

	return &dmTestEnv{
		convStore:     convFakeStore,
		convService:   convSvc,
		conversations: convs,
		fakeLLM:       fLLM,
		policyChecker: policyChecker,
		streamService: streamSvc,
		mockAPI:       mockAPI,
		mmClient:      mmClient,
		mcpMgr:        mcpMgr,
		botService:    botsService,
		botID:         botID,
		userID:        userID,
		channelID:     channelID,
		channel:       channel,
		user:          user,
	}
}

// testMCPClientManager implements llmcontext.MCPClientManager for testing.
type testMCPClientManager struct {
	tools      []llm.Tool
	errors     *mcp.Errors
	onGetTools func()

	// scoped, when set, mints scoped sessions for agents in scoped channel
	// mode.
	scoped           *mcp.ClientManager
	scopedCatalogs   atomic.Int32
	unscopedCatalogs atomic.Int32
	// dmOnly mirrors ServerConfig.DMOnly: these servers are left out of
	// selections that exclude DM-only servers and described instead.
	dmOnly []llm.DMOnlyMCPServer
	// dmOnlyOrigins maps each dmOnly server name to its origin.
	dmOnlyOrigins map[string]string
}

func (m *testMCPClientManager) isDMOnlyOrigin(origin string) bool {
	for _, dmOnlyOrigin := range m.dmOnlyOrigins {
		if dmOnlyOrigin == origin {
			return true
		}
	}
	return false
}

func (m *testMCPClientManager) DescribeDMOnlyMCPServers(_ context.Context, _ mcp.CatalogRequest, selection mcp.ToolSelection) []llm.DMOnlyMCPServer {
	if !selection.ExcludeDMOnlyServers {
		return nil
	}
	var described []llm.DMOnlyMCPServer
	for _, server := range m.dmOnly {
		if selection.Allows(m.dmOnlyOrigins[server.Name]) {
			described = append(described, server)
		}
	}
	return described
}

func (m *testMCPClientManager) MintScopedSession(ctx context.Context, req mcp.ScopedSessionRequest) (*mcp.ScopedRun, error) {
	if m.scoped == nil {
		return nil, mcp.ErrScopedSessionsUnavailable
	}
	return m.scoped.MintScopedSession(ctx, req)
}

func (m *testMCPClientManager) ScopedSessionsAvailable() bool {
	return m.scoped != nil && m.scoped.ScopedSessionsAvailable()
}

func (m *testMCPClientManager) GetToolsWithSelection(_ context.Context, req mcp.CatalogRequest, selection mcp.ToolSelection) ([]llm.Tool, *mcp.Errors) {
	if m.onGetTools != nil {
		m.onGetTools()
	}
	if req.Scoped != nil {
		m.scopedCatalogs.Add(1)
	} else {
		m.unscopedCatalogs.Add(1)
	}

	tools := make([]llm.Tool, 0, len(m.tools))
	for _, tool := range m.tools {
		if !selection.Allows(tool.ServerOrigin) {
			continue
		}
		if selection.ExcludeDMOnlyServers && m.isDMOnlyOrigin(tool.ServerOrigin) {
			continue
		}
		tools = append(tools, tool)
	}
	return tools, m.errors
}

// --- Test: new DM creates conversation entity and returns stream ----------

func TestDMNewConversation_CreatesConversationAndTurns(t *testing.T) {
	env := setupDMTestEnv(t, dmMakeTextStream("Hello!"))

	post := &model.Post{
		Id:        "post1",
		UserId:    env.userID,
		ChannelId: env.channelID,
		Message:   "Hello bot",
	}

	convResult, err := env.conversations.CreateOrGetDMConversation(
		env.botID,
		env.user,
		env.channel,
		post,
		nil, // llmContext
	)
	require.NoError(t, err)
	require.NotNil(t, convResult)
	require.NotEmpty(t, convResult.ConversationID)
	require.True(t, convResult.IsNew)

	streamResult, err := env.conversations.ProcessDMRequest(context.Background(), convResult.ConversationID, env.botService.GetBotByID(env.botID), nil)
	require.NoError(t, err)
	require.NotNil(t, streamResult)
	require.NotNil(t, streamResult.Stream)

	// Verify conversation was created
	conv := env.convStore.getConv(convResult.ConversationID)
	require.NotNil(t, conv)
	assert.Equal(t, env.userID, conv.UserID)
	assert.Equal(t, env.botID, conv.BotID)
	assert.Equal(t, "conversation", conv.Operation)

	// Verify user turn exists
	turns := env.convStore.turnsFor(convResult.ConversationID)
	require.GreaterOrEqual(t, len(turns), 1)
	assert.Equal(t, "user", turns[0].Role)
	assert.Equal(t, 1, turns[0].Sequence)
}

// --- Test: continuing DM reads turns, not posts ---------------------------

func TestDMContinueConversation_ReadsTurnsNotPosts(t *testing.T) {
	env := setupDMTestEnv(t, dmMakeTextStream("Follow-up response"))

	// Pre-create a conversation
	rootPostID := "root1"
	env.mmClient.posts = map[string]*model.Post{rootPostID: {Id: rootPostID}}
	channelID := env.channelID
	createResult, err := env.convService.CreateConversation(conversation.CreateConversationParams{
		UserID:       env.userID,
		BotID:        env.botID,
		ChannelID:    &channelID,
		RootPostID:   &rootPostID,
		Operation:    "conversation",
		SystemPrompt: "You are helpful.",
		UserMessage:  "First message",
	})
	require.NoError(t, err)

	post := &model.Post{
		Id:        "post2",
		UserId:    env.userID,
		ChannelId: env.channelID,
		RootId:    rootPostID,
		Message:   "Follow up question",
	}

	convResult, err := env.conversations.CreateOrGetDMConversation(
		env.botID,
		env.user,
		env.channel,
		post,
		nil,
	)
	require.NoError(t, err)
	require.NotNil(t, convResult)

	streamResult, err := env.conversations.ProcessDMRequest(context.Background(), convResult.ConversationID, env.botService.GetBotByID(env.botID), nil)
	require.NoError(t, err)
	require.NotNil(t, streamResult)

	// Should use existing conversation
	assert.Equal(t, createResult.ConversationID, convResult.ConversationID)
	assert.False(t, convResult.IsNew)

	// Verify the new user turn was appended
	turns := env.convStore.turnsFor(convResult.ConversationID)
	require.GreaterOrEqual(t, len(turns), 2)
	lastUserTurn := turns[len(turns)-1]
	assert.Equal(t, "user", lastUserTurn.Role)

	var blocks []conversation.ContentBlock
	require.NoError(t, json.Unmarshal(lastUserTurn.Content, &blocks))
	require.Len(t, blocks, 1)
	assert.Equal(t, "Follow up question", blocks[0].Text)

	// The LLM should have been called with posts built from turns (system + user1 + user2)
	env.fakeLLM.mu.Lock()
	require.Len(t, env.fakeLLM.requests, 1)
	req := env.fakeLLM.requests[0]
	env.fakeLLM.mu.Unlock()
	assert.Equal(t, llm.PostRoleSystem, req.Posts[0].Role)
	assert.GreaterOrEqual(t, len(req.Posts), 3) // system + 2 user turns
}

// --- Test: a reply in an archived DM thread restores its conversation ------

func TestDMReplyInArchivedThread(t *testing.T) {
	tests := []struct {
		name string
		// rootPost is what the fake Mattermost returns for the thread root;
		// nil means the post is gone.
		rootPost     func(id string) *model.Post
		wantRestored bool
	}{
		{
			name:         "restores the conversation with its history",
			rootPost:     func(id string) *model.Post { return &model.Post{Id: id} },
			wantRestored: true,
		},
		{
			name:     "never restores a conversation whose root post was deleted",
			rootPost: func(id string) *model.Post { return &model.Post{Id: id, DeleteAt: model.GetMillis()} },
		},
		{
			name:     "never restores a conversation whose root post is gone",
			rootPost: func(string) *model.Post { return nil },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := setupDMTestEnv(t, dmMakeTextStream("Follow-up response"))

			rootPostID := "root1"
			if root := tt.rootPost(rootPostID); root != nil {
				env.mmClient.posts = map[string]*model.Post{rootPostID: root}
			}
			channelID := env.channelID
			createResult, err := env.convService.CreateConversation(conversation.CreateConversationParams{
				UserID:       env.userID,
				BotID:        env.botID,
				ChannelID:    &channelID,
				RootPostID:   &rootPostID,
				Operation:    "conversation",
				SystemPrompt: "You are helpful.",
				UserMessage:  "First message",
			})
			require.NoError(t, err)
			env.convStore.archive(createResult.ConversationID)
			archivedAt := env.convStore.deleteAt(createResult.ConversationID)

			post := &model.Post{
				Id:        "post2",
				UserId:    env.userID,
				ChannelId: env.channelID,
				RootId:    rootPostID,
				Message:   "Follow up question",
			}
			convResult, err := env.conversations.CreateOrGetDMConversation(env.botID, env.user, env.channel, post, nil)

			if !tt.wantRestored {
				require.ErrorIs(t, err, conversation.ErrRootPostDeleted)
				assert.Equal(t, archivedAt, env.convStore.deleteAt(createResult.ConversationID), "the conversation must stay archived")
				assert.Len(t, env.convStore.turnsFor(createResult.ConversationID), 1, "no turn is added")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, createResult.ConversationID, convResult.ConversationID, "reply must continue the archived conversation, not start a new one")
			assert.False(t, convResult.IsNew)

			restored, err := env.convService.GetConversation(convResult.ConversationID)
			require.NoError(t, err, "the conversation must be active again")
			assert.Zero(t, restored.DeleteAt)
			assert.Len(t, env.convStore.turnsFor(convResult.ConversationID), 2, "history and the new user turn")
		})
	}
}

// --- Test: auto-run tools use ToolRunner and write turns with shared=true -

func TestDMAutoRunTools_ToolRunnerExecutesAndWritesTurns(t *testing.T) {
	toolCall := llm.ToolCall{
		ID:           "tc_01",
		Name:         "get_weather",
		Arguments:    json.RawMessage(`{"city":"NYC"}`),
		ServerOrigin: "https://mcp.example.com",
	}

	env := setupDMTestEnv(t,
		dmMakeToolCallStream([]llm.ToolCall{toolCall}),
		dmMakeTextStream("It's 72F and sunny"),
	)

	env.policyChecker.setAutoRun("https://mcp.example.com", "get_weather")

	toolStore := llm.NewToolStore()
	toolStore.AddTools([]llm.Tool{
		{
			Name:         "get_weather",
			Description:  "Gets the weather",
			ServerOrigin: "https://mcp.example.com",
			Resolver: func(_ context.Context, _ *llm.Context, args llm.ToolArgumentGetter) (string, error) {
				return "72F and sunny", nil
			},
		},
	})
	llmCtx := &llm.Context{Tools: toolStore}

	post := &model.Post{
		Id:        "post1",
		UserId:    env.userID,
		ChannelId: env.channelID,
		Message:   "What is the weather?",
	}

	convResult, err := env.conversations.CreateOrGetDMConversation(
		env.botID,
		env.user,
		env.channel,
		post,
		llmCtx,
	)
	require.NoError(t, err)
	require.NotNil(t, convResult)
	require.NotEmpty(t, convResult.ConversationID)

	streamResult, err := env.conversations.ProcessDMRequest(context.Background(), convResult.ConversationID, env.botService.GetBotByID(env.botID), llmCtx)
	require.NoError(t, err)
	require.NotNil(t, streamResult)

	// Consume the stream so the tool runner goroutine completes
	// and tool turns are written via the callback.
	_, _ = streamResult.Stream.ReadAll()

	// Verify tool turns were written
	turns := env.convStore.turnsFor(convResult.ConversationID)

	// Expect: user(1) + assistant-with-tool-use(2) + tool_result(3)
	require.GreaterOrEqual(t, len(turns), 3)

	foundToolUse := false
	foundToolResult := false
	for _, turn := range turns {
		var blocks []conversation.ContentBlock
		if unmarshalErr := json.Unmarshal(turn.Content, &blocks); unmarshalErr != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == conversation.BlockTypeToolUse {
				foundToolUse = true
				require.NotNil(t, b.Shared, "shared field should be set")
				assert.True(t, *b.Shared, "DM tool blocks should have shared=true")
			}
			if b.Type == conversation.BlockTypeToolResult {
				foundToolResult = true
				require.NotNil(t, b.Shared, "shared field should be set")
				assert.True(t, *b.Shared, "DM tool result blocks should have shared=true")
			}
		}
	}
	assert.True(t, foundToolUse, "should have tool_use content block")
	assert.True(t, foundToolResult, "should have tool_result content block")
}

// An agent with MaxToolTurns 1 still runs its one tool round, persists it, and
// answers with tools off afterwards.
func TestDMMaxToolTurnsOne_PersistsToolTurnAndAnswers(t *testing.T) {
	toolCall := llm.ToolCall{
		ID:           "tc_01",
		Name:         "get_weather",
		Arguments:    json.RawMessage(`{"city":"NYC"}`),
		ServerOrigin: "https://mcp.example.com",
	}
	env := setupDMTestEnv(t,
		dmMakeToolCallStream([]llm.ToolCall{toolCall}),
		dmMakeTextStream("It's 72F and sunny"),
	)
	env.policyChecker.setAutoRun("https://mcp.example.com", "get_weather")

	toolStore := llm.NewToolStore()
	toolStore.AddTools([]llm.Tool{{
		Name:         "get_weather",
		Description:  "Gets the weather",
		ServerOrigin: "https://mcp.example.com",
		Resolver: func(_ context.Context, _ *llm.Context, _ llm.ToolArgumentGetter) (string, error) {
			return "72F and sunny", nil
		},
	}})
	llmCtx := &llm.Context{Tools: toolStore}

	post := &model.Post{Id: "post1", UserId: env.userID, ChannelId: env.channelID, Message: "What is the weather?"}
	convResult, err := env.conversations.CreateOrGetDMConversation(env.botID, env.user, env.channel, post, llmCtx)
	require.NoError(t, err)

	bot := env.botService.GetBotByID(env.botID)
	cfg := bot.GetConfig()
	cfg.MaxToolTurns = 1
	bot = bots.NewBot(cfg, bot.GetService(), bot.GetMMBot(), env.fakeLLM)
	env.botService.SetBotsForTesting([]*bots.Bot{bot})

	streamResult, err := env.conversations.ProcessDMRequest(context.Background(), convResult.ConversationID, bot, llmCtx)
	require.NoError(t, err)

	var sawEnd bool
	var text string
	for event := range streamResult.Stream.Stream {
		switch event.Type {
		case llm.EventTypeEnd:
			sawEnd = true
		case llm.EventTypeText:
			text += event.Value.(string)
		case llm.EventTypeError:
			t.Fatalf("unexpected error event: %v", event.Value)
		}
	}
	assert.True(t, sawEnd, "the run must end with an End event")
	assert.Equal(t, "It's 72F and sunny", text)

	require.Len(t, env.fakeLLM.requests, 2)
	finalPosts := env.fakeLLM.requests[1].Posts
	assert.Contains(t, finalPosts[len(finalPosts)-1].Message, llm.ToolIterationLimitUserMessage,
		"the call after the only allowed tool round must carry the iteration-limit message")

	var foundToolResult bool
	for _, turn := range env.convStore.turnsFor(convResult.ConversationID) {
		var blocks []conversation.ContentBlock
		if json.Unmarshal(turn.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == conversation.BlockTypeToolResult && b.ToolUseID == "tc_01" {
				foundToolResult = true
			}
		}
	}
	assert.True(t, foundToolResult, "the executed tool round must be persisted")
}

// --- Test: manual approval returns stream with unresolved tool calls ------

func TestDMManualApprovalTools_ToolRunnerReturnsUnresolved(t *testing.T) {
	toolCall := llm.ToolCall{
		ID:           "tc_01",
		Name:         "run_dangerous",
		Arguments:    json.RawMessage(`{"cmd":"delete"}`),
		ServerOrigin: "https://mcp.example.com",
	}

	env := setupDMTestEnv(t,
		dmMakeToolCallStream([]llm.ToolCall{toolCall}),
	)

	// No auto-run policy -> manual approval required
	// (default policy is "ask")
	toolStore := llm.NewToolStore()
	toolStore.AddTools([]llm.Tool{
		{
			Name:         "run_dangerous",
			Description:  "Runs a dangerous command",
			ServerOrigin: "https://mcp.example.com",
			Resolver: func(_ context.Context, ctx *llm.Context, args llm.ToolArgumentGetter) (string, error) {
				return "should not execute", nil
			},
		},
	})
	llmCtx := &llm.Context{Tools: toolStore}

	post := &model.Post{
		Id:        "post1",
		UserId:    env.userID,
		ChannelId: env.channelID,
		Message:   "Do something dangerous",
	}

	convResult, err := env.conversations.CreateOrGetDMConversation(
		env.botID,
		env.user,
		env.channel,
		post,
		llmCtx,
	)
	require.NoError(t, err)
	require.NotNil(t, convResult)

	streamResult, err := env.conversations.ProcessDMRequest(context.Background(), convResult.ConversationID, env.botService.GetBotByID(env.botID), llmCtx)
	require.NoError(t, err)
	require.NotNil(t, streamResult)
	require.NotNil(t, streamResult.Stream)

	// Consume stream and check for tool call events
	var foundToolCalls bool
	for event := range streamResult.Stream.Stream {
		if event.Type == llm.EventTypeToolCallBatch {
			foundToolCalls = true
		}
	}
	assert.True(t, foundToolCalls, "stream should contain unresolved tool call events")

	// No tool_result turns should exist
	turns := env.convStore.turnsFor(convResult.ConversationID)
	for _, turn := range turns {
		assert.NotEqual(t, "tool_result", turn.Role,
			"no tool_result turns should exist when tools weren't executed")
	}
}

func TestDMUnknownToolReturnsErrorInsteadOfApproval(t *testing.T) {
	toolCall := llm.ToolCall{
		ID:           "tc_unknown",
		Name:         "ghost_tool",
		Arguments:    json.RawMessage(`{"query":"hello"}`),
		ServerOrigin: "https://mcp.example.com",
	}

	env := setupDMTestEnv(t,
		dmMakeToolCallStream([]llm.ToolCall{toolCall}),
		dmMakeTextStream("I cannot use that tool"),
	)

	llmCtx := &llm.Context{Tools: llm.NewToolStore()}
	post := &model.Post{
		Id:        "post1",
		UserId:    env.userID,
		ChannelId: env.channelID,
		Message:   "Use a ghost tool",
	}

	convResult, err := env.conversations.CreateOrGetDMConversation(
		env.botID,
		env.user,
		env.channel,
		post,
		llmCtx,
	)
	require.NoError(t, err)
	require.NotNil(t, convResult)

	streamResult, err := env.conversations.ProcessDMRequest(context.Background(), convResult.ConversationID, env.botService.GetBotByID(env.botID), llmCtx)
	require.NoError(t, err)
	require.NotNil(t, streamResult)

	text, readErr := streamResult.Stream.ReadAll()
	require.NoError(t, readErr)
	assert.Equal(t, "I cannot use that tool", text)

	turns := env.convStore.turnsFor(convResult.ConversationID)
	var foundErrorToolUse bool
	var foundErrorToolResult bool
	for _, turn := range turns {
		var blocks []conversation.ContentBlock
		if unmarshalErr := json.Unmarshal(turn.Content, &blocks); unmarshalErr != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case conversation.BlockTypeToolUse:
				if b.Name == "ghost_tool" {
					assert.Equal(t, conversation.StatusError, b.Status)
					foundErrorToolUse = true
				}
			case conversation.BlockTypeToolResult:
				if b.ToolUseID == "tc_unknown" {
					assert.Equal(t, conversation.StatusError, b.Status)
					assert.Contains(t, b.Content, "unknown tool ghost_tool")
					foundErrorToolResult = true
				}
			}
		}
	}
	assert.True(t, foundErrorToolUse, "unknown tool_use should be persisted as an error, not pending approval")
	assert.True(t, foundErrorToolResult, "unknown tool should have an error tool_result")

	env.fakeLLM.mu.Lock()
	require.Len(t, env.fakeLLM.requests, 2)
	secondReq := env.fakeLLM.requests[1]
	env.fakeLLM.mu.Unlock()
	require.NotEmpty(t, secondReq.Posts)
	botPost := secondReq.Posts[len(secondReq.Posts)-1]
	require.Len(t, botPost.ToolUse, 1)
	assert.Equal(t, llm.ToolCallStatusError, botPost.ToolUse[0].Status)
	assert.Equal(t, "unknown tool ghost_tool", botPost.ToolUse[0].Result)
}

// --- Test: conversation ID returned for setting on response post ----------

func TestDMConversationIDProp_ReturnedForResponsePost(t *testing.T) {
	tests := []struct {
		name        string
		isNewConv   bool
		preCreateFn func(t *testing.T, env *dmTestEnv) string // returns rootPostID
	}{
		{
			name:      "new conversation returns conversation ID",
			isNewConv: true,
		},
		{
			name:      "continuing conversation returns conversation ID",
			isNewConv: false,
			preCreateFn: func(t *testing.T, env *dmTestEnv) string {
				rootPostID := "root1"
				channelID := env.channelID
				_, err := env.convService.CreateConversation(conversation.CreateConversationParams{
					UserID:       env.userID,
					BotID:        env.botID,
					ChannelID:    &channelID,
					RootPostID:   &rootPostID,
					Operation:    "conversation",
					SystemPrompt: "system",
					UserMessage:  "first",
				})
				require.NoError(t, err)
				env.mmClient.posts = map[string]*model.Post{rootPostID: {Id: rootPostID}}
				return rootPostID
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := setupDMTestEnv(t, dmMakeTextStream("response"))

			var post *model.Post
			if tc.isNewConv {
				post = &model.Post{
					Id:        "post1",
					UserId:    env.userID,
					ChannelId: env.channelID,
					Message:   "Hello",
				}
			} else {
				rootPostID := tc.preCreateFn(t, env)
				post = &model.Post{
					Id:        "post2",
					UserId:    env.userID,
					ChannelId: env.channelID,
					RootId:    rootPostID,
					Message:   "Follow up",
				}
			}

			convResult, err := env.conversations.CreateOrGetDMConversation(
				env.botID,
				env.user,
				env.channel,
				post,
				nil,
			)
			require.NoError(t, err)
			assert.NotEmpty(t, convResult.ConversationID,
				"conversation ID must be returned so caller can set it on the response post")
		})
	}
}

// --- Test: title generation flag ------------------------------------------

func TestDMTitleGeneration_IsNewFlagForCaller(t *testing.T) {
	tests := []struct {
		name      string
		isNew     bool
		setupFn   func(t *testing.T, env *dmTestEnv) *model.Post
		expectNew bool
	}{
		{
			name:  "new conversation sets IsNew=true",
			isNew: true,
			setupFn: func(t *testing.T, env *dmTestEnv) *model.Post {
				return &model.Post{
					Id:        "post1",
					UserId:    env.userID,
					ChannelId: env.channelID,
					Message:   "Hello",
				}
			},
			expectNew: true,
		},
		{
			name:  "continuation sets IsNew=false",
			isNew: false,
			setupFn: func(t *testing.T, env *dmTestEnv) *model.Post {
				rootPostID := "root1"
				channelID := env.channelID
				_, err := env.convService.CreateConversation(conversation.CreateConversationParams{
					UserID:       env.userID,
					BotID:        env.botID,
					ChannelID:    &channelID,
					RootPostID:   &rootPostID,
					Operation:    "conversation",
					SystemPrompt: "system",
					UserMessage:  "first",
				})
				require.NoError(t, err)
				env.mmClient.posts = map[string]*model.Post{rootPostID: {Id: rootPostID}}
				return &model.Post{
					Id:        "post2",
					UserId:    env.userID,
					ChannelId: env.channelID,
					RootId:    rootPostID,
					Message:   "Follow up",
				}
			},
			expectNew: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := setupDMTestEnv(t, dmMakeTextStream("response"))
			post := tc.setupFn(t, env)

			convResult, err := env.conversations.CreateOrGetDMConversation(
				env.botID,
				env.user,
				env.channel,
				post,
				nil,
			)
			require.NoError(t, err)
			assert.Equal(t, tc.expectNew, convResult.IsNew,
				"IsNew flag should indicate whether title generation is needed")
		})
	}
}

// --- Test: DM tool shared flag is always true ------------------------------

func TestDMToolSharedFlag_AlwaysTrue(t *testing.T) {
	toolCall := llm.ToolCall{
		ID:           "tc_01",
		Name:         "tool_a",
		Arguments:    json.RawMessage(`{}`),
		ServerOrigin: "https://example.com",
	}

	env := setupDMTestEnv(t,
		dmMakeToolCallStream([]llm.ToolCall{toolCall}),
		dmMakeTextStream("Done"),
	)

	env.policyChecker.setAutoRun("https://example.com", "tool_a")

	toolStore := llm.NewToolStore()
	toolStore.AddTools([]llm.Tool{
		{
			Name:         "tool_a",
			Description:  "A tool",
			ServerOrigin: "https://example.com",
			Resolver: func(_ context.Context, _ *llm.Context, args llm.ToolArgumentGetter) (string, error) {
				return "result", nil
			},
		},
	})

	post := &model.Post{
		Id:        "post1",
		UserId:    env.userID,
		ChannelId: env.channelID,
		Message:   "Run tool_a",
	}

	convResult, err := env.conversations.CreateOrGetDMConversation(
		env.botID,
		env.user,
		env.channel,
		post,
		&llm.Context{Tools: toolStore},
	)
	require.NoError(t, err)

	streamResult, err := env.conversations.ProcessDMRequest(context.Background(), convResult.ConversationID, env.botService.GetBotByID(env.botID), &llm.Context{Tools: toolStore})
	require.NoError(t, err)
	require.NotNil(t, streamResult)

	// Consume the stream so the tool runner goroutine completes
	// and tool turns are written via the callback.
	_, _ = streamResult.Stream.ReadAll()

	turns := env.convStore.turnsFor(convResult.ConversationID)
	for _, turn := range turns {
		var blocks []conversation.ContentBlock
		if unmarshalErr := json.Unmarshal(turn.Content, &blocks); unmarshalErr != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == conversation.BlockTypeToolUse || b.Type == conversation.BlockTypeToolResult {
				require.NotNil(t, b.Shared)
				assert.True(t, *b.Shared,
					"all tool blocks in DM must have shared=true (type=%s)", b.Type)
			}
		}
	}
}

// --- Test: completion request is built from turns, not from thread posts --

func TestDMCompletionRequest_BuiltFromTurns(t *testing.T) {
	env := setupDMTestEnv(t, dmMakeTextStream("response"))

	// Pre-create conversation with known content
	rootPostID := "root1"
	env.mmClient.posts = map[string]*model.Post{rootPostID: {Id: rootPostID}}
	channelID := env.channelID
	createResult, err := env.convService.CreateConversation(conversation.CreateConversationParams{
		UserID:       env.userID,
		BotID:        env.botID,
		ChannelID:    &channelID,
		RootPostID:   &rootPostID,
		Operation:    "conversation",
		SystemPrompt: "Be helpful.",
		UserMessage:  "What is 2+2?",
	})
	require.NoError(t, err)

	post := &model.Post{
		Id:        "post2",
		UserId:    env.userID,
		ChannelId: env.channelID,
		RootId:    rootPostID,
		Message:   "And what is 3+3?",
	}
	if env.mmClient.posts == nil {
		env.mmClient.posts = map[string]*model.Post{}
	}
	env.mmClient.posts[post.Id] = post

	convResult, err := env.conversations.CreateOrGetDMConversation(
		env.botID,
		env.user,
		env.channel,
		post,
		nil,
	)
	require.NoError(t, err)
	assert.Equal(t, createResult.ConversationID, convResult.ConversationID)

	_, err = env.conversations.ProcessDMRequest(context.Background(), convResult.ConversationID, env.botService.GetBotByID(env.botID), nil)
	require.NoError(t, err)

	// Verify the CompletionRequest sent to the LLM
	env.fakeLLM.mu.Lock()
	require.Len(t, env.fakeLLM.requests, 1)
	req := env.fakeLLM.requests[0]
	env.fakeLLM.mu.Unlock()

	// First post should be system prompt
	assert.Equal(t, llm.PostRoleSystem, req.Posts[0].Role)
	assert.Equal(t, "Be helpful.", req.Posts[0].Message)

	// Should contain both user messages from turns
	assert.Contains(t, req.Posts[1].Message, "What is 2+2?")
	assert.Contains(t, req.Posts[2].Message, "And what is 3+3?")
}

func (s *fakeConvStore) HasLiveStreamingTurn(string, int64) (bool, error) {
	return false, nil
}

// --- Test: generated titles never replace a user's rename -------------------

// The title is generated asynchronously after the first reply, so in the
// product view the user can rename the conversation first. The generated
// title must then be dropped, and only a saved title is announced.
func TestDMTitleGenerationKeepsUserRename(t *testing.T) {
	tests := []struct {
		name         string
		renameDuring bool
		wantTitle    string
		wantEvent    bool
	}{
		{name: "generated title is saved and sent to the owner", wantTitle: "Test Title", wantEvent: true},
		{name: "rename during generation survives", renameDuring: true, wantTitle: "Named by me"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := setupDMTestEnv(t, dmMakeTextStream("Hello!"))
			env.streamService.finished = make(chan string, 1)
			env.convStore.titleSet = make(chan bool, 1)
			if tt.renameDuring {
				env.fakeLLM.onTitle = func() {
					env.convStore.mu.Lock()
					defer env.convStore.mu.Unlock()
					for _, conv := range env.convStore.conversations {
						conv.Title = "Named by me"
					}
				}
			}

			env.conversations.MessageHasBeenPosted(nil, &model.Post{
				Id:        model.NewId(),
				UserId:    env.userID,
				ChannelId: env.channelID,
				Message:   "Hello bot",
			})

			select {
			case <-env.streamService.finished:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "response never finished streaming")
			}
			var updated bool
			select {
			case updated = <-env.convStore.titleSet:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "generated title was never written")
			}
			assert.Equal(t, tt.wantEvent, updated)

			env.convStore.mu.Lock()
			require.Len(t, env.convStore.conversations, 1)
			var conv store.Conversation
			for _, c := range env.convStore.conversations {
				conv = *c
			}
			env.convStore.mu.Unlock()
			assert.Equal(t, tt.wantTitle, conv.Title)

			titleEvents := func() []fakeWebSocketEvent {
				var out []fakeWebSocketEvent
				for _, ev := range env.mmClient.publishedWebSocketEvents() {
					if ev.event == conversation.WebsocketEventConversationUpdated {
						out = append(out, ev)
					}
				}
				return out
			}
			if !tt.wantEvent {
				assert.Empty(t, titleEvents())
				return
			}
			require.Eventually(t, func() bool { return len(titleEvents()) == 1 }, 5*time.Second, 10*time.Millisecond)
			ev := titleEvents()[0]
			assert.Equal(t, map[string]any{"conversation_id": conv.ID, "title": "Test Title"}, ev.payload)
			assert.Equal(t, &model.WebsocketBroadcast{UserId: env.userID}, ev.broadcast)
		})
	}
}

func (*fakeConvStore) ClaimStaleStreamingTurn(string, int64) (bool, error) {
	return false, nil
}

func (*fakeConvStore) ReleaseStreamingTurnClaim(string) error {
	return nil
}
