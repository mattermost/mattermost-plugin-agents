// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginmcp

import "context"

// userIDKeyType and sessionIDKeyType are unexported context key types so
// external packages cannot inject fake caller identity under the same keys.
type (
	userIDKeyType    struct{}
	sessionIDKeyType struct{}
)

var (
	userIDKey    = userIDKeyType{}
	sessionIDKey = sessionIDKeyType{}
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
