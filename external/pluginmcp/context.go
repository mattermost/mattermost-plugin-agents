// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginmcp

import "context"

// userIDKeyType and related unexported key types prevent external packages
// from injecting fake caller or conversation context under the same keys.
type (
	userIDKeyType         struct{}
	sessionIDKeyType      struct{}
	rootPostIDKeyType     struct{}
	channelIDKeyType      struct{}
	conversationIDKeyType struct{}
	responsePostIDKeyType struct{}
)

var (
	userIDKey         = userIDKeyType{}
	sessionIDKey      = sessionIDKeyType{}
	rootPostIDKey     = rootPostIDKeyType{}
	channelIDKey      = channelIDKeyType{}
	conversationIDKey = conversationIDKeyType{}
	responsePostIDKey = responsePostIDKeyType{}
)

// GetUserID returns the Mattermost user ID extracted from X-Mattermost-UserID
// by ServeHTTP, or "" if none was set. Tool handlers should call this instead
// of reading headers directly.
func GetUserID(ctx context.Context) string {
	if v, ok := ctx.Value(userIDKey).(string); ok {
		return v
	}
	return ""
}

func withUserID(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, userIDKey, userID)
}

// GetSessionID returns the Mattermost session ID extracted from
// X-Mattermost-Session-ID by ServeHTTP, or "" if none was set. Tool handlers
// should call this instead of reading headers directly when evaluating
// session-scoped permissions (such as ABAC file-download policies).
func GetSessionID(ctx context.Context) string {
	if v, ok := ctx.Value(sessionIDKey).(string); ok {
		return v
	}
	return ""
}

func withSessionID(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, sessionIDKey, sessionID)
}

// RootPostIDFromContext returns the Mattermost thread root post ID extracted
// from X-Mattermost-Root-Post-ID by ServeHTTP, or "" if none was set.
func RootPostIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(rootPostIDKey).(string); ok {
		return v
	}
	return ""
}

func withRootPostID(ctx context.Context, rootPostID string) context.Context {
	return context.WithValue(ctx, rootPostIDKey, rootPostID)
}

// ChannelIDFromContext returns the Mattermost channel ID extracted from
// X-Mattermost-Channel-ID by ServeHTTP, or "" if none was set.
func ChannelIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(channelIDKey).(string); ok {
		return v
	}
	return ""
}

func withChannelID(ctx context.Context, channelID string) context.Context {
	return context.WithValue(ctx, channelIDKey, channelID)
}

// ConversationIDFromContext returns the Agents conversation ID extracted from
// X-Mattermost-Conversation-ID by ServeHTTP, or "" if none was set.
func ConversationIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(conversationIDKey).(string); ok {
		return v
	}
	return ""
}

func withConversationID(ctx context.Context, conversationID string) context.Context {
	return context.WithValue(ctx, conversationIDKey, conversationID)
}

// ResponsePostIDFromContext returns the bot response post ID extracted from
// X-Mattermost-Response-Post-ID by ServeHTTP, or "" if none was set.
func ResponsePostIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(responsePostIDKey).(string); ok {
		return v
	}
	return ""
}

func withResponsePostID(ctx context.Context, responsePostID string) context.Context {
	return context.WithValue(ctx, responsePostIDKey, responsePostID)
}
