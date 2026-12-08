// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/mock"
)

// newPassthroughAccessChecker builds an ABAC checker that always reports
// no_policy, so tests exercise pure legacy permission behavior.
func newPassthroughAccessChecker() *accesscontrol.Checker {
	return accesscontrol.New(accesscontrol.PassthroughClient{}, nil, accesscontrol.NoMCPServerIDs, nil)
}

type fakeWebSocketEvent struct {
	event     string
	payload   map[string]any
	broadcast *model.WebsocketBroadcast
}

type fakeMMClient struct {
	users       map[string]*model.User
	postThreads map[string]*model.PostList
	// kvMu guards kv: run reservations are released from stream goroutines.
	kvMu            sync.Mutex
	kv              map[string]any
	createdPosts    []*model.Post
	allowCreatePost bool
	// assignPostIDs and markPluginPosts make CreatePost behave like the
	// plugin API: it assigns IDs and marks every post from_plugin.
	assignPostIDs   bool
	markPluginPosts bool
	// createPostErr, when set, sees each post as created and can fail it
	// before it is recorded.
	createPostErr  func(*model.Post) error
	updatedPosts   []*model.Post
	deletedPostIDs []string
	kvDeletes      []string
	posts          map[string]*model.Post
	// gonePosts are never found by GetPost, even if present in postThreads or
	// with liveRoots enabled.
	gonePosts map[string]bool
	// liveRoots makes GetPost return a live post for IDs not in posts/gonePosts.
	liveRoots            bool
	channels             map[string]*model.Channel
	ephemeralPosts       []*model.Post
	ephemeralPostUserIDs []string
	fileInfos            map[string]*model.FileInfo
	files                map[string][]byte
	onUpdatePost         func(*model.Post)
	// wsMu guards websocketEvents: title generation publishes from a
	// background goroutine.
	wsMu            sync.Mutex
	websocketEvents []fakeWebSocketEvent
	// dmChannelID, when set, is the channel DM posts are created in.
	dmChannelID string
	dmPosts     []*model.Post
	// directChannelRequests counts GetDirectChannel calls, which create the
	// DM in production.
	directChannelRequests int
	// postErrors are returned by GetPost for their post IDs.
	postErrors map[string]error
	// postThreadErrors are returned by GetPostThread for their post IDs.
	postThreadErrors map[string]error
	// kvExpiries records the TTL of each key's latest expiring write.
	kvExpiries map[string]time.Duration
	// onKVReserve runs when KVCompareAndSetWithExpiry claims a new key (oldValue == nil).
	onKVReserve func(key string)
	// unreadableChannels are channels HasPermissionToChannel denies.
	unreadableChannels map[string]bool
	// unpostableChannels are channels where HasPermissionToChannel denies
	// PermissionCreatePost only.
	unpostableChannels map[string]bool

	// logMu guards logErrors and logWarns: background goroutines (e.g. title generation)
	// may log while the test goroutine reads.
	logMu     sync.Mutex
	logErrors []string
	logWarns  []string
}

func (c *fakeMMClient) GetUser(userID string) (*model.User, error) {
	user, ok := c.users[userID]
	if !ok {
		return nil, errors.New("user not found")
	}
	return user, nil
}

func (c *fakeMMClient) GetPostThread(postID string) (*model.PostList, error) {
	if err := c.postThreadErrors[postID]; err != nil {
		return nil, err
	}
	postList, ok := c.postThreads[postID]
	if !ok {
		return nil, errors.New("thread not found")
	}
	return postList, nil
}

func (c *fakeMMClient) CreatePost(post *model.Post) error {
	if !c.allowCreatePost {
		return errors.New("not implemented")
	}
	if c.assignPostIDs && post.Id == "" {
		post.Id = model.NewId()
	}
	if c.markPluginPosts {
		post.AddProp("from_plugin", "true")
	}
	if c.createPostErr != nil {
		if err := c.createPostErr(post); err != nil {
			return err
		}
	}
	cloned := post.Clone()
	c.createdPosts = append(c.createdPosts, cloned)
	if post.Id != "" && c.posts != nil {
		c.posts[post.Id] = cloned
	}
	return nil
}

func (c *fakeMMClient) UpdatePost(post *model.Post) error {
	c.updatedPosts = append(c.updatedPosts, post.Clone())
	if c.onUpdatePost != nil {
		c.onUpdatePost(post)
	}
	return nil
}

func (c *fakeMMClient) DeletePost(postID string) error {
	c.deletedPostIDs = append(c.deletedPostIDs, postID)
	delete(c.posts, postID)
	return nil
}

func (c *fakeMMClient) KVGet(key string, value any) error {
	c.kvMu.Lock()
	stored, ok := c.kv[key]
	c.kvMu.Unlock()
	if !ok {
		return mmapi.ErrKVNotFound
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func (c *fakeMMClient) KVSet(key string, value any) error {
	c.kvMu.Lock()
	defer c.kvMu.Unlock()
	if c.kv == nil {
		c.kv = make(map[string]any)
	}
	c.kv[key] = value
	return nil
}

func (c *fakeMMClient) KVSetWithExpiry(key string, value any, _ time.Duration) error {
	return c.KVSet(key, value)
}

// kvValue reads a KV entry under the lock.
func (c *fakeMMClient) kvValue(key string) (any, bool) {
	c.kvMu.Lock()
	defer c.kvMu.Unlock()
	v, ok := c.kv[key]
	return v, ok
}

// KVCompareAndSet mirrors the plugin KV: a nil newValue deletes the key.
func (c *fakeMMClient) KVCompareAndSet(key string, oldValue, newValue any) (bool, error) {
	c.kvMu.Lock()
	defer c.kvMu.Unlock()
	if c.kv == nil {
		c.kv = make(map[string]any)
	}
	current, ok := c.kv[key]
	if oldValue == nil {
		if ok {
			return false, nil
		}
		c.kv[key] = newValue
		return true, nil
	}
	if !ok {
		return false, nil
	}
	currentJSON, err := json.Marshal(current)
	if err != nil {
		return false, err
	}
	oldJSON, err := json.Marshal(oldValue)
	if err != nil {
		return false, err
	}
	if string(currentJSON) != string(oldJSON) {
		return false, nil
	}
	if newValue == nil {
		delete(c.kv, key)
		return true, nil
	}
	c.kv[key] = newValue
	return true, nil
}

func (c *fakeMMClient) KVCompareAndSetWithExpiry(key string, oldValue, newValue any, ttl time.Duration) (bool, error) {
	ok, err := c.KVCompareAndSet(key, oldValue, newValue)
	if ok && err == nil {
		if c.kvExpiries == nil {
			c.kvExpiries = make(map[string]time.Duration)
		}
		c.kvExpiries[key] = ttl
	}
	if ok && err == nil && oldValue == nil && c.onKVReserve != nil {
		c.onKVReserve(key)
	}
	return ok, err
}

func (c *fakeMMClient) KVDelete(key string) error {
	c.kvMu.Lock()
	defer c.kvMu.Unlock()
	delete(c.kv, key)
	c.kvDeletes = append(c.kvDeletes, key)
	return nil
}

func (c *fakeMMClient) AddReaction(*model.Reaction) error {
	return errors.New("not implemented")
}

func (c *fakeMMClient) GetPost(postID string) (*model.Post, error) {
	if err := c.postErrors[postID]; err != nil {
		return nil, err
	}
	if c.gonePosts[postID] {
		return nil, pluginapi.ErrNotFound
	}
	if c.posts != nil {
		if post, ok := c.posts[postID]; ok {
			return post, nil
		}
	}
	if c.liveRoots {
		return &model.Post{Id: postID}, nil
	}
	return nil, pluginapi.ErrNotFound
}

func (c *fakeMMClient) GetPostsSince(string, int64) (*model.PostList, error) {
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) GetPostsBefore(string, string, int, int) (*model.PostList, error) {
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) DM(senderID, _ string, post *model.Post) error {
	if c.dmChannelID == "" {
		return errors.New("not implemented")
	}
	if post.Id == "" {
		post.Id = model.NewId()
	}
	post.UserId = senderID
	post.ChannelId = c.dmChannelID
	c.dmPosts = append(c.dmPosts, post)
	return nil
}

func (c *fakeMMClient) GetTeam(string) (*model.Team, error) {
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) GetChannel(channelID string) (*model.Channel, error) {
	if c.channels != nil {
		if ch, ok := c.channels[channelID]; ok {
			return ch, nil
		}
	}
	return nil, errors.New("channel not found")
}

func (c *fakeMMClient) GetDirectChannel(string, string) (*model.Channel, error) {
	c.directChannelRequests++
	if c.dmChannelID == "" {
		return nil, errors.New("not implemented")
	}
	return c.GetChannel(c.dmChannelID)
}

func (c *fakeMMClient) PublishWebSocketEvent(event string, payload map[string]any, broadcast *model.WebsocketBroadcast) {
	c.wsMu.Lock()
	defer c.wsMu.Unlock()
	c.websocketEvents = append(c.websocketEvents, fakeWebSocketEvent{
		event:     event,
		payload:   payload,
		broadcast: broadcast,
	})
}

// publishedWebSocketEvents returns a copy of the events published so far.
func (c *fakeMMClient) publishedWebSocketEvents() []fakeWebSocketEvent {
	c.wsMu.Lock()
	defer c.wsMu.Unlock()
	return slices.Clone(c.websocketEvents)
}

func (c *fakeMMClient) GetConfig() *model.Config {
	return &model.Config{LocalizationSettings: model.LocalizationSettings{DefaultServerLocale: model.NewPointer("en")}}
}

func (c *fakeMMClient) LogError(msg string, _ ...any) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	c.logErrors = append(c.logErrors, msg)
}

// loggedErrors returns a snapshot of the error-level log messages.
func (c *fakeMMClient) loggedErrors() []string {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	return append([]string(nil), c.logErrors...)
}

func (c *fakeMMClient) LogWarn(msg string, keyValuePairs ...any) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	c.logWarns = append(c.logWarns, fmt.Sprintf("%s %v", msg, keyValuePairs))
}

// loggedWarnings returns a snapshot of the warn-level log lines, each the
// message followed by its key/value pairs.
func (c *fakeMMClient) loggedWarnings() []string {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	return append([]string(nil), c.logWarns...)
}

func (c *fakeMMClient) GetUserByUsername(string) (*model.User, error) {
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) GetUserStatus(string) (*model.Status, error) {
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) HasPermissionTo(string, *model.Permission) bool {
	return true
}

func (c *fakeMMClient) GetPluginStatus(string) (*model.PluginStatus, error) {
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) PluginHTTP(*http.Request) *http.Response {
	return nil
}

func (c *fakeMMClient) LogDebug(string, ...any) {}

func (c *fakeMMClient) GetChannelByName(string, string, bool) (*model.Channel, error) {
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) HasPermissionToChannel(_, channelID string, permission *model.Permission) bool {
	if permission == model.PermissionCreatePost && c.unpostableChannels[channelID] {
		return false
	}
	return !c.unreadableChannels[channelID]
}

func (c *fakeMMClient) HasPermissionToFileAction(sessionID, _, _ string) bool {
	return sessionID != ""
}

func (c *fakeMMClient) GetFileInfo(fileID string) (*model.FileInfo, error) {
	if c.fileInfos != nil {
		if info, ok := c.fileInfos[fileID]; ok {
			return info, nil
		}
	}
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) GetFile(fileID string) (io.ReadCloser, error) {
	if data, ok := c.files[fileID]; ok {
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) UploadFile(io.Reader, string, string) (*model.FileInfo, error) {
	return nil, errors.New("not implemented")
}

func (c *fakeMMClient) SendEphemeralPost(userID string, post *model.Post) {
	c.ephemeralPosts = append(c.ephemeralPosts, post.Clone())
	c.ephemeralPostUserIDs = append(c.ephemeralPostUserIDs, userID)
}

type fakeStreamingService struct {
	streamedPosts []*model.Post
	// finished, when set, receives the ID of each post whose stream ends.
	finished chan string
	// stopAtExecuting ends a stream once a tool batch starts executing, as a
	// Stop or a lost turn lease does, without reading the rest.
	stopAtExecuting bool

	mu      sync.Mutex
	cancels map[string]context.CancelFunc
}

func (s *fakeStreamingService) StreamToNewPost(_ context.Context, _ string, _ string, _ *llm.TextStreamResult, post *model.Post, _ string) error {
	s.streamedPosts = append(s.streamedPosts, post.Clone())
	return nil
}

func (s *fakeStreamingService) StreamToNewDM(context.Context, string, *llm.TextStreamResult, string, *model.Post, string) error {
	return nil
}

func (s *fakeStreamingService) consume(stream *llm.TextStreamResult) {
	if stream == nil {
		return
	}
	if !s.stopAtExecuting {
		_, _ = stream.ReadAll()
		return
	}
	for event := range stream.Stream {
		if batch, ok := event.Value.(llm.ToolCallBatch); ok && batch.Phase == llm.ToolCallPhaseExecuting {
			return
		}
	}
}

func (s *fakeStreamingService) StreamToPost(_ context.Context, stream *llm.TextStreamResult, _ *model.Post, _ string, _ string) {
	s.consume(stream)
}

func (s *fakeStreamingService) StreamContinuationToPost(_ context.Context, stream *llm.TextStreamResult, _ *model.Post, _ string, _ string) {
	s.consume(stream)
}

func (s *fakeStreamingService) StopStreaming(string) {}

// GetStreamingContext and FinishStreaming mirror the real service: finishing
// a post's stream cancels its context.
func (s *fakeStreamingService) GetStreamingContext(inCtx context.Context, postID string) (context.Context, error) {
	ctx, cancel := context.WithCancel(inCtx)
	s.mu.Lock()
	if s.cancels == nil {
		s.cancels = map[string]context.CancelFunc{}
	}
	s.cancels[postID] = cancel
	s.mu.Unlock()
	return ctx, nil
}

func (s *fakeStreamingService) FinishStreaming(postID string) {
	s.mu.Lock()
	if cancel, ok := s.cancels[postID]; ok {
		cancel()
		delete(s.cancels, postID)
	}
	s.mu.Unlock()
	if s.finished != nil {
		s.finished <- postID
	}
}

type testToolProvider struct {
	tools []llm.Tool
}

func (p *testToolProvider) GetTools(_ *bots.Bot, _ *llm.Context) []llm.Tool {
	return p.tools
}

// testToolCallingConfig implements conversations.ConfigProvider for testing
type testToolCallingConfig struct {
	enableChannelMentionToolCalling bool
	enableAmbientAutoReply          bool
	enableGenerativeUI              bool
}

func (c *testToolCallingConfig) EnableChannelMentionToolCalling() bool {
	return c.enableChannelMentionToolCalling
}

func (c *testToolCallingConfig) EnableAmbientAutoReply() bool {
	return c.enableAmbientAutoReply
}

func (c *testToolCallingConfig) GenerativeUIEnabledForAgent(bot llm.BotConfig) bool {
	return config.GenerativeUIEnabledForAgent(c.enableGenerativeUI, bot)
}

func (c *testToolCallingConfig) AllowNativeWebSearchInChannels() bool {
	return false
}

func (c *testToolCallingConfig) MCP() mcp.Config {
	return mcp.Config{}
}

// overrideMockLicense replaces GetLicense expectations so a LicenseChecker
// built over mockAPI reports the given license.
func overrideMockLicense(mockAPI *plugintest.API, license *model.License) {
	filtered := make([]*mock.Call, 0, len(mockAPI.ExpectedCalls))
	for _, call := range mockAPI.ExpectedCalls {
		if call.Method != "GetLicense" {
			filtered = append(filtered, call)
		}
	}
	mockAPI.ExpectedCalls = filtered
	mockAPI.On("GetLicense").Return(license).Maybe()
}

type livePostClient struct {
	mmapi.Client
}

func (livePostClient) GetPost(postID string) (*model.Post, error) {
	return &model.Post{Id: postID}, nil
}
