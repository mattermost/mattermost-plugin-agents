// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/logger"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/tools"
	"github.com/stretchr/testify/require"
)

func TestInMemoryServerCreation(t *testing.T) {
	config := mcpserver.InMemoryConfig{
		MMServerURL: "http://localhost:8065",
		DevMode:     false,
	}

	mcpLogger, err := logger.CreateLoggerWithOptions(false, "")
	require.NoError(t, err)

	server, err := mcpserver.NewInMemoryServer(config, mcpLogger, nil, nil, func() bool { return true }, tools.PluginBackends{})
	require.NoError(t, err)

	// Test creating a client transport (without validation by passing nil resolver)
	_, err = server.CreateConnectionForUser(context.Background(), "test_user_123", "", nil)
	require.NoError(t, err)
}
