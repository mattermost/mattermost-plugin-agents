// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// setupTestOAuthManager creates a test OAuth manager with mocked dependencies
func setupTestOAuthManager(t *testing.T) (*OAuthManager, *mocks.MockClient) {
	return setupTestOAuthManagerWithLookup(t, nil)
}

func setupTestOAuthManagerWithLookup(t *testing.T, lookup ServerConfigLookup) (*OAuthManager, *mocks.MockClient) {
	return setupTestOAuthManagerFull(t, lookup, nil)
}

func setupTestOAuthManagerFull(t *testing.T, lookup ServerConfigLookup, httpClient *http.Client) (*OAuthManager, *mocks.MockClient) {
	mockClient := mocks.NewMockClient(t)
	// Discovery emits step-by-step LogDebug diagnostics; they are never
	// asserted on, so accept them everywhere. LogWarn is deliberately NOT
	// stubbed here: tests register it explicitly, so an unexpected warning
	// (e.g. an unintended lenient fallback) fails the test.
	mockClient.On("LogDebug", mock.AnythingOfType("string"), mock.Anything).Return().Maybe()
	manager := NewOAuthManager(mockClient, "http://test.com/callback", httpClient, lookup)
	return manager, mockClient
}

func TestStartURL(t *testing.T) {
	manager, _ := setupTestOAuthManagerFull(t, nil, nil)
	manager.callbackURL = "https://mattermost.example.com/plugins/mattermost-ai/oauth/callback"

	require.Equal(t,
		"https://mattermost.example.com/plugins/mattermost-ai/mcp/oauth/OAuth%20Server/start",
		manager.StartURL("OAuth Server"),
	)
}

func TestBuildClientCredentialsKey(t *testing.T) {
	_, _ = setupTestOAuthManager(t)

	tests := []struct {
		name      string
		serverURL string
		wantSame  bool
		otherURL  string
	}{
		{
			name:      "basic URL",
			serverURL: "https://api.example.com",
			wantSame:  true,
			otherURL:  "https://api.example.com",
		},
		{
			name:      "different URLs produce different keys",
			serverURL: "https://api.example.com",
			wantSame:  false,
			otherURL:  "https://api.different.com",
		},
		{
			name:      "URL with path",
			serverURL: "https://api.example.com/v1/mcp",
			wantSame:  true,
			otherURL:  "https://api.example.com/v1/mcp",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key1 := buildClientCredentialsKey(tt.serverURL, tt.serverURL, tt.serverURL+"/token")
			key2 := buildClientCredentialsKey(tt.otherURL, tt.otherURL, tt.otherURL+"/token")

			// Keys should always start with the prefix
			require.Contains(t, key1, "mcp_oauth_client_v3")
			require.Contains(t, key2, "mcp_oauth_client_v3")

			// Keys should be consistent for same URL
			if tt.wantSame {
				require.Equal(t, key1, key2)
			} else {
				require.NotEqual(t, key1, key2)
			}
		})
	}
}

func TestBuildSessionKey(t *testing.T) {
	_, _ = setupTestOAuthManager(t)

	tests := []struct {
		name   string
		userID string
		state  string
	}{
		{
			name:   "basic session key",
			userID: "user123",
			state:  "state456",
		},
		{
			name:   "different user and state",
			userID: "user789",
			state:  "state999",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := buildSessionKey(tt.userID, tt.state)

			// Should contain both user ID and state
			require.Contains(t, key, tt.userID)
			require.Contains(t, key, tt.state)
			require.Contains(t, key, "oauth_session")

			// Should be consistent for same inputs
			key2 := buildSessionKey(tt.userID, tt.state)
			require.Equal(t, key, key2)
		})
	}

	// Different inputs must produce different keys
	key1 := buildSessionKey("user123", "state456")
	key2 := buildSessionKey("user789", "state999")
	require.NotEqual(t, key1, key2)
}

func TestLoadOrCreateClientCredentials_ExistingCredentials(t *testing.T) {
	manager, mockClient := setupTestOAuthManager(t)

	serverURL := "https://api.example.com"
	existingCreds := &ClientCredentials{
		ClientID:            "existing-client-id",
		ClientSecret:        "existing-client-secret",
		ServerURL:           serverURL,
		MCPServerOrigin:     normalizeServerOrigin(serverURL),
		TokenEndpointOrigin: normalizeServerOrigin(serverURL + "/token"),
		CreatedAt:           time.Now(),
	}

	// Mock KV store returning existing credentials
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.ClientCredentials")).Run(func(args mock.Arguments) {
		creds := args.Get(1).(*ClientCredentials)
		*creds = *existingCreds
	}).Return(nil)

	ctx := context.Background()
	creds, err := manager.loadOrCreateClientCredentials(ctx, serverURL, serverURL, serverURL+"/token", nil, "", nil)

	require.NoError(t, err)
	require.NotNil(t, creds)
	require.Equal(t, existingCreds.ClientID, creds.ClientID)
	require.Equal(t, existingCreds.ClientSecret, creds.ClientSecret)
	require.Equal(t, existingCreds.ServerURL, creds.ServerURL)
}

func TestLoadOrCreateClientCredentials_StaticCredentials(t *testing.T) {
	manager, _ := setupTestOAuthManager(t)

	serverURL := "https://github.com/login/oauth"
	staticCreds := &StaticOAuthCredentials{
		ClientID:     "static-github-client-id",
		ClientSecret: "static-github-client-secret",
	}

	ctx := context.Background()
	creds, err := manager.loadOrCreateClientCredentials(ctx, serverURL, serverURL, serverURL+"/token", staticCreds, "", nil)

	require.NoError(t, err)
	require.NotNil(t, creds)
	require.Equal(t, "static-github-client-id", creds.ClientID)
	require.Equal(t, "static-github-client-secret", creds.ClientSecret)
	require.Equal(t, serverURL, creds.ServerURL)
}

func TestLoadOrCreateClientCredentials_StaticCredentialsSkipKVStore(t *testing.T) {
	manager, mockClient := setupTestOAuthManager(t)

	serverURL := "https://github.com/login/oauth"
	staticCreds := &StaticOAuthCredentials{
		ClientID:     "static-client-id",
		ClientSecret: "static-client-secret",
	}

	ctx := context.Background()
	creds, err := manager.loadOrCreateClientCredentials(ctx, serverURL, serverURL, serverURL+"/token", staticCreds, "", nil)

	require.NoError(t, err)
	require.NotNil(t, creds)
	require.Equal(t, "static-client-id", creds.ClientID)
	require.Equal(t, "static-client-secret", creds.ClientSecret)
	mockClient.AssertNotCalled(t, "KVGet", mock.Anything, mock.Anything)
}

func TestLoadOrCreateClientCredentials_NilStaticCredsFallsBackToKVStore(t *testing.T) {
	manager, mockClient := setupTestOAuthManager(t)

	serverURL := "https://api.example.com"
	existingCreds := &ClientCredentials{
		ClientID:            "kv-client-id",
		ClientSecret:        "kv-client-secret",
		ServerURL:           serverURL,
		MCPServerOrigin:     normalizeServerOrigin(serverURL),
		TokenEndpointOrigin: normalizeServerOrigin(serverURL + "/token"),
		CreatedAt:           time.Now(),
	}

	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.ClientCredentials")).Run(func(args mock.Arguments) {
		creds := args.Get(1).(*ClientCredentials)
		*creds = *existingCreds
	}).Return(nil)

	ctx := context.Background()
	creds, err := manager.loadOrCreateClientCredentials(ctx, serverURL, serverURL, serverURL+"/token", nil, "", nil)

	require.NoError(t, err)
	require.NotNil(t, creds)
	require.Equal(t, "kv-client-id", creds.ClientID)
	require.Equal(t, "kv-client-secret", creds.ClientSecret)
	mockClient.AssertCalled(t, "KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.ClientCredentials"))
}

func TestLoadOrCreateClientCredentials_EmptyStaticCredsFallsBackToKVStore(t *testing.T) {
	manager, mockClient := setupTestOAuthManager(t)

	serverURL := "https://api.example.com"
	existingCreds := &ClientCredentials{
		ClientID:            "kv-client-id",
		ClientSecret:        "kv-client-secret",
		ServerURL:           serverURL,
		MCPServerOrigin:     normalizeServerOrigin(serverURL),
		TokenEndpointOrigin: normalizeServerOrigin(serverURL + "/token"),
		CreatedAt:           time.Now(),
	}

	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.ClientCredentials")).Run(func(args mock.Arguments) {
		creds := args.Get(1).(*ClientCredentials)
		*creds = *existingCreds
	}).Return(nil)

	ctx := context.Background()
	creds, err := manager.loadOrCreateClientCredentials(ctx, serverURL, serverURL, serverURL+"/token", &StaticOAuthCredentials{}, "", nil)

	require.NoError(t, err)
	require.NotNil(t, creds)
	require.Equal(t, "kv-client-id", creds.ClientID)
	require.Equal(t, "kv-client-secret", creds.ClientSecret)
	mockClient.AssertCalled(t, "KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.ClientCredentials"))
}

func TestResolveOAuthConfig_FallbackStripsPathFromServerURL(t *testing.T) {
	// Verifies the Atlassian JIRA MCP scenario: the server URL has a path
	// (e.g. /v1/mcp), protected resource metadata is unavailable, and
	// authorization server metadata is only at the base well-known URL.
	// Per MCP spec, the path must be stripped for auth server discovery.
	var serverURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			w.Header().Set("Content-Type", "application/json")
			metadata := oauthex.AuthServerMeta{
				Issuer:                        serverURL,
				AuthorizationEndpoint:         "https://auth.example.com/authorize",
				TokenEndpoint:                 "https://auth.example.com/token",
				CodeChallengeMethodsSupported: []string{"S256"},
			}
			_ = json.NewEncoder(w).Encode(metadata)
		default:
			// Protected resource metadata and path-suffixed well-known both 404
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	serverURL = server.URL

	manager, mockClient := setupTestOAuthManagerFull(t, nil, server.Client())
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.staticIssuerPin")).Return(mmapi.ErrKVNotFound)
	mockClient.On("KVCompareAndSet", mock.AnythingOfType("string"), nil, mock.AnythingOfType("*mcp.staticIssuerPin")).Return(true, nil)

	staticCreds := &StaticOAuthCredentials{
		ClientID:     "test-client",
		ClientSecret: "test-secret",
	}

	ctx := context.Background()
	resolved, err := manager.resolveOAuthConfig(ctx, "test-server", server.URL+"/v1/mcp", "", staticCreds, nil)

	require.NoError(t, err)
	config := resolved.config
	require.NotNil(t, config)
	require.Equal(t, "https://auth.example.com/authorize", config.Endpoint.AuthURL)
	require.Equal(t, "https://auth.example.com/token", config.Endpoint.TokenURL)
	require.Equal(t, "test-client", config.ClientID)
}

func TestInitiateOAuthFlowAuthorizationParams(t *testing.T) {
	const spacedName = " access_type "

	testCases := []struct {
		name          string
		params        map[string]string
		endpointQuery string
		want          map[string]string
		absent        []string
		wantErr       string
	}{
		{name: "no parameters", absent: []string{"access_type"}},
		{
			name:   "configured parameters are added",
			params: map[string]string{"access_type": "offline", "prompt": "consent"},
			want:   map[string]string{"access_type": "offline", "prompt": "consent"},
		},
		{
			name: "reserved parameters in a stored config are ignored",
			params: map[string]string{
				"state":          "fixed",
				"code_challenge": "fixed",
				"resource":       "https://other.example.com",
				"redirect_uri":   "https://other.example.com/callback",
				"response_mode":  "form_post",
			},
			absent: []string{"response_mode"},
		},
		{
			name:   "invalid entries in a stored config are ignored",
			params: map[string]string{spacedName: "offline", "prompt": " ", "hint": " padded "},
			absent: []string{spacedName, "access_type", "prompt", "hint"},
		},
		{
			name:          "unrelated endpoint parameters are kept",
			params:        map[string]string{"access_type": "offline"},
			endpointQuery: "tenant=acme",
			want:          map[string]string{"access_type": "offline", "tenant": "acme"},
		},
		{
			name:          "a parameter the endpoint already sets is refused",
			params:        map[string]string{"access_type": "offline"},
			endpointQuery: "access_type=online",
			wantErr:       `"access_type"`,
		},
		{
			name:          "a parameter the endpoint already sets in another case is refused",
			params:        map[string]string{"access_type": "offline"},
			endpointQuery: "Access_Type=online",
			wantErr:       `"access_type"`,
		},
		{
			name:          "a malformed endpoint query is refused",
			params:        map[string]string{"access_type": "offline"},
			endpointQuery: "tenant=%zz",
			wantErr:       "invalid authorization endpoint query",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var serverURL string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/.well-known/oauth-authorization-server" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				authorizationEndpoint := serverURL + "/authorize"
				if tc.endpointQuery != "" {
					authorizationEndpoint += "?" + tc.endpointQuery
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(oauthex.AuthServerMeta{
					Issuer:                        serverURL,
					AuthorizationEndpoint:         authorizationEndpoint,
					TokenEndpoint:                 serverURL + "/token",
					CodeChallengeMethodsSupported: []string{"S256"},
				})
			}))
			defer server.Close()
			serverURL = server.URL

			manager, kv := newStatefulKVManager(t, nil, server.Client())
			authURL, err := manager.InitiateOAuthFlowForServer(context.Background(), "user-id", ServerConfig{
				ID:                  "server-id",
				Name:                "YouTrack",
				Enabled:             true,
				BaseURL:             serverURL + "/mcp",
				ClientID:            "static-client",
				ClientSecret:        "static-secret",
				AuthorizationParams: tc.params,
			})

			// Only a sign-in that goes ahead pins the issuer.
			issuerPinned := slices.ContainsFunc(slices.Collect(maps.Keys(kv.data)), func(key string) bool {
				return strings.HasPrefix(key, "mcp_oauth_issuer_pin_v1_")
			})
			assert.Equal(t, tc.wantErr == "", issuerPinned)

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			parsed, err := url.Parse(authURL)
			require.NoError(t, err)
			query, err := url.ParseQuery(parsed.RawQuery)
			require.NoError(t, err)

			for key, value := range tc.want {
				assert.Equal(t, []string{value}, query[key], key)
			}
			for _, key := range tc.absent {
				assert.NotContains(t, query, key)
			}

			// Whatever is configured, the flow's own parameters are present
			// once, with the values the flow generated.
			for _, key := range []string{"state", "code_challenge"} {
				require.Len(t, query[key], 1, key)
				assert.NotEmpty(t, query.Get(key), key)
				assert.NotEqual(t, "fixed", query.Get(key), key)
			}
			for key, value := range map[string]string{
				"response_type":         "code",
				"client_id":             "static-client",
				"redirect_uri":          "http://test.com/callback",
				"resource":              serverURL + "/mcp",
				"code_challenge_method": "S256",
			} {
				assert.Equal(t, []string{value}, query[key], key)
			}
		})
	}
}

func TestResolveOAuthConfig_UsesDiscoveredRegistrationEndpoint(t *testing.T) {
	var serverURL string
	registrationCalled := false
	hostMetadataCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource/mcp":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(oauthex.ProtectedResourceMetadata{
				Resource:             serverURL + "/mcp",
				AuthorizationServers: []string{serverURL + "/resources/res_123"},
			})
		case "/.well-known/oauth-authorization-server/resources/res_123":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(oauthex.AuthServerMeta{
				Issuer:                        serverURL + "/resources/res_123",
				AuthorizationEndpoint:         serverURL + "/authorize",
				TokenEndpoint:                 serverURL + "/token",
				RegistrationEndpoint:          serverURL + "/resources/res_123/register",
				CodeChallengeMethodsSupported: []string{"S256"},
			})
		case "/resources/res_123/register":
			registrationCalled = true
			assert.Equal(t, http.MethodPost, r.Method)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"client_id":     "registered-client",
				"client_secret": "registered-secret",
			})
		case "/.well-known/oauth-authorization-server":
			hostMetadataCalled = true
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	serverURL = server.URL

	manager, mockClient := setupTestOAuthManagerFull(t, nil, server.Client())
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.staticIssuerPin")).Return(mmapi.ErrKVNotFound)
	mockClient.On("KVCompareAndSet", mock.AnythingOfType("string"), nil, mock.AnythingOfType("*mcp.staticIssuerPin")).Return(true, nil)
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.ClientCredentials")).Return(nil).Once()
	mockClient.On("KVSet", mock.AnythingOfType("string"), mock.Anything).Return(nil).Once()

	resolved, err := manager.resolveOAuthConfig(context.Background(), "test-server", serverURL+"/mcp", serverURL+"/.well-known/oauth-protected-resource/mcp", nil, nil)

	require.NoError(t, err)
	config := resolved.config
	require.True(t, registrationCalled)
	require.False(t, hostMetadataCalled)
	require.Equal(t, "registered-client", config.ClientID)
	require.Equal(t, serverURL+"/authorize", config.Endpoint.AuthURL)
	require.Equal(t, serverURL+"/token", config.Endpoint.TokenURL)
}

func TestStaticCredsHelpers(t *testing.T) {
	tests := []struct {
		name         string
		creds        *StaticOAuthCredentials
		wantClientID string
	}{
		{
			name:         "nil creds returns empty string",
			creds:        nil,
			wantClientID: "",
		},
		{
			name: "populated creds returns value",
			creds: &StaticOAuthCredentials{
				ClientID:     "test-id",
				ClientSecret: "test-secret",
			},
			wantClientID: "test-id",
		},
		{
			name:         "empty creds returns empty string",
			creds:        &StaticOAuthCredentials{},
			wantClientID: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.wantClientID, staticCredsClientID(tt.creds))
		})
	}
}

func TestOAuthNeededStateLifecycle(t *testing.T) {
	manager, mockClient := setupTestOAuthManager(t)

	const userID = "user123"
	const serverID = "GitHub"
	const authURL = "https://mattermost.example.com/plugins/mattermost-ai/mcp/oauth/GitHub/start?resource_metadata=https%3A%2F%2Fapi.githubcopilot.com%2F.well-known%2Foauth-protected-resource%2Fmcp"

	mockClient.On("KVSetWithExpiry", buildAuthNeededKey(userID, serverID), mock.AnythingOfType("*mcp.OAuthNeededState"), oauthNeededStateTTL).
		Run(func(args mock.Arguments) {
			state := args.Get(1).(*OAuthNeededState)
			require.Equal(t, authURL, state.AuthURL)
			require.False(t, state.SeenAt.IsZero())
		}).
		Return(nil).
		Once()

	require.NoError(t, manager.StoreAuthNeededState(userID, serverID, authURL))

	mockClient.On("KVGet", buildAuthNeededKey(userID, serverID), mock.AnythingOfType("*mcp.OAuthNeededState")).
		Run(func(args mock.Arguments) {
			state := args.Get(1).(*OAuthNeededState)
			*state = OAuthNeededState{
				AuthURL: authURL,
				SeenAt:  time.Now(),
			}
		}).
		Return(nil).
		Once()

	state, err := manager.LoadAuthNeededState(userID, serverID)
	require.NoError(t, err)
	require.NotNil(t, state)
	require.Equal(t, authURL, state.AuthURL)

	mockClient.On("KVDelete", buildAuthNeededKey(userID, serverID)).
		Return(nil).
		Once()

	require.NoError(t, manager.DeleteAuthNeededState(userID, serverID))
}

func TestDeleteUserTokenCleanup(t *testing.T) {
	const userID = "user123"
	const serverID = "GitHub"

	tokenErr := model.NewAppError("test", "token_delete_failed", nil, "token delete failed", http.StatusInternalServerError)
	authNeededErr := model.NewAppError("test", "auth_needed_delete_failed", nil, "auth-needed delete failed", http.StatusInternalServerError)

	testCases := []struct {
		name                string
		tokenDeleteErr      error
		authNeededDeleteErr error
		expectedErr         error
	}{
		{
			name:           "returns token delete error after auth-needed cleanup",
			tokenDeleteErr: tokenErr,
			expectedErr:    tokenErr,
		},
		{
			name:                "returns auth-needed cleanup error",
			authNeededDeleteErr: authNeededErr,
			expectedErr:         authNeededErr,
		},
		{
			name:                "joins both cleanup errors",
			tokenDeleteErr:      tokenErr,
			authNeededDeleteErr: authNeededErr,
			expectedErr:         tokenErr,
		},
		{
			name:        "succeeds when both deletes succeed",
			expectedErr: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			manager, mockClient := setupTestOAuthManager(t)

			// No stored grant to revoke: revocation is skipped and the delete
			// proceeds. (Revocation behavior itself is covered separately.)
			mockClient.On("KVGet", buildTokenKey(userID, serverID), mock.AnythingOfType("*[]uint8")).
				Return(mmapi.ErrKVNotFound).
				Once()
			mockClient.On("KVDelete", buildTokenKey(userID, serverID)).
				Return(tc.tokenDeleteErr).
				Once()
			mockClient.On("KVDelete", buildAuthNeededKey(userID, serverID)).
				Return(tc.authNeededDeleteErr).
				Once()

			err := manager.DeleteUserToken(context.Background(), userID, serverID)

			if tc.expectedErr == nil {
				require.NoError(t, err)
				return
			}

			require.ErrorIs(t, err, tc.expectedErr)
			if tc.authNeededDeleteErr != nil {
				require.ErrorIs(t, err, tc.authNeededDeleteErr)
			}
		})
	}
}

func TestProcessCallback_InvalidSession(t *testing.T) {
	manager, mockClient := setupTestOAuthManager(t)

	userID := "user123"
	state := "test-state"
	code := "auth-code"

	// Missing session must surface as an error rather than nil-panic on
	// session.State below. Asserting ErrorIs against the sentinel pins
	// that the wrap chain survives ProcessCallback's fmt.Errorf and is
	// not hostage to the user-facing wording.
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.OAuthSession")).Return(mmapi.ErrKVNotFound)

	ctx := context.Background()
	session, err := manager.ProcessCallback(ctx, userID, state, code, "")

	require.Error(t, err)
	require.Nil(t, session)
	require.ErrorIs(t, err, mmapi.ErrKVNotFound)
	require.Contains(t, err.Error(), "invalid or expired session")
}

func TestProcessCallback_StateValidation(t *testing.T) {
	manager, mockClient := setupTestOAuthManager(t)

	userID := "user123"
	serverID := "server456"
	serverURL := "https://api.example.com"
	correctState := "correct-state"
	wrongState := "wrong-state"

	// Test mismatched states
	session := &OAuthSession{
		UserID:       userID,
		ServerID:     serverID,
		ServerURL:    serverURL,
		CodeVerifier: "test-verifier",
		State:        correctState,
		CreatedAt:    time.Now(),
	}

	// Mock session retrieval for state mismatch test
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.OAuthSession")).Run(func(args mock.Arguments) {
		sess := args.Get(1).(*OAuthSession)
		*sess = *session
	}).Return(nil).Once()
	mockClient.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Once()

	ctx := context.Background()
	session, err := manager.ProcessCallback(ctx, userID, wrongState, "auth-code", "")

	require.Error(t, err)
	require.Nil(t, session)
	require.Contains(t, err.Error(), "state mismatch")
	mockClient.AssertCalled(t, "KVDelete", mock.AnythingOfType("string"))
}

func TestProcessCallback_UserIDValidation(t *testing.T) {
	manager, mockClient := setupTestOAuthManager(t)

	correctUserID := "user123"
	wrongUserID := "wrong-user"
	serverID := "server456"
	serverURL := "https://api.example.com"
	state := "test-state"

	// Create test session with specific user ID
	session := &OAuthSession{
		UserID:       correctUserID,
		ServerID:     serverID,
		ServerURL:    serverURL,
		CodeVerifier: "test-verifier",
		State:        state,
		CreatedAt:    time.Now(),
	}

	// Mock session retrieval
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.OAuthSession")).Run(func(args mock.Arguments) {
		sess := args.Get(1).(*OAuthSession)
		*sess = *session
	}).Return(nil)
	mockClient.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Once()

	ctx := context.Background()
	session, err := manager.ProcessCallback(ctx, wrongUserID, state, "auth-code", "")

	require.Error(t, err)
	require.Nil(t, session)
	require.Contains(t, err.Error(), "user ID mismatch")
	require.Contains(t, err.Error(), correctUserID)
	require.Contains(t, err.Error(), wrongUserID)
	mockClient.AssertCalled(t, "KVDelete", mock.AnythingOfType("string"))
}

func TestProcessCallbackReturnsSessionWhenAuthNeededCleanupFails(t *testing.T) {
	userID := "user123"
	serverID := "server456"
	state := "test-state"
	code := "auth-code"

	var authServer *httptest.Server
	authServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource":
			http.NotFound(w, r)
		case "/.well-known/oauth-authorization-server":
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(oauthex.AuthServerMeta{
				Issuer:                        authServer.URL,
				AuthorizationEndpoint:         authServer.URL + "/authorize",
				TokenEndpoint:                 authServer.URL + "/token",
				CodeChallengeMethodsSupported: []string{"S256"},
			}))
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-token",
				"token_type":   "Bearer",
				"expires_in":   3600,
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer authServer.Close()

	lookup := func(id string) (ServerConfig, bool) {
		if id == serverID {
			return ServerConfig{
				Name:         serverID,
				BaseURL:      authServer.URL,
				ClientID:     "client-id",
				ClientSecret: "client-secret",
			}, true
		}
		return ServerConfig{}, false
	}
	manager, mockClient := setupTestOAuthManagerFull(t, lookup, authServer.Client())

	session := &OAuthSession{
		UserID:         userID,
		ServerID:       serverID,
		ServerURL:      authServer.URL,
		CodeVerifier:   "test-verifier",
		State:          state,
		StaticClientID: "client-id",
		CreatedAt:      time.Now(),
		Issuer:         authServer.URL,
		AuthServerURL:  authServer.URL,
		TokenEndpoint:  authServer.URL + "/token",
		ClientID:       "client-id",
	}
	clearErr := model.NewAppError("test", "auth_needed_delete_failed", nil, "auth-needed delete failed", http.StatusInternalServerError)

	mockClient.On("KVGet", buildSessionKey(userID, state), mock.AnythingOfType("*mcp.OAuthSession")).
		Run(func(args mock.Arguments) {
			sess := args.Get(1).(*OAuthSession)
			*sess = *session
		}).
		Return(nil).
		Once()
	mockClient.On("KVSet", buildTokenKey(userID, serverID), mock.Anything).
		Return(nil).
		Once()
	mockClient.On("KVDelete", buildAuthNeededKey(userID, serverID)).
		Return(clearErr).
		Once()
	mockClient.On("KVDelete", buildSessionKey(userID, state)).
		Return(nil).
		Once()
	mockClient.On("LogWarn", "Failed to clear OAuth-needed state after successful callback", mock.Anything).
		Return().
		Once()

	gotSession, err := manager.ProcessCallback(context.Background(), userID, state, code, "")

	require.NoError(t, err)
	require.Equal(t, session, gotSession)
}

func TestProcessCallback_RederivesStaticCredsFromConfig(t *testing.T) {
	serverID := "my-server"
	serverURL := "https://api.example.com"

	lookup := func(id string) (ServerConfig, bool) {
		if id == serverID {
			return ServerConfig{
				Name:         serverID,
				BaseURL:      serverURL,
				ClientID:     "cfg-client-id",
				ClientSecret: "cfg-client-secret",
			}, true
		}
		return ServerConfig{}, false
	}

	manager, mockClient := setupTestOAuthManagerFull(t, lookup, &http.Client{})

	userID := "user123"
	state := "test-state"

	session := &OAuthSession{
		UserID:            userID,
		ServerID:          serverID,
		ServerURL:         serverURL,
		ServerMetadataURL: "",
		CodeVerifier:      "test-verifier",
		State:             state,
		StaticClientID:    "cfg-client-id",
		CreatedAt:         time.Now(),
		Issuer:            serverURL,
		AuthServerURL:     serverURL,
		TokenEndpoint:     serverURL + "/token",
		ClientID:          "cfg-client-id",
	}

	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.OAuthSession")).Run(func(args mock.Arguments) {
		sess := args.Get(1).(*OAuthSession)
		*sess = *session
	}).Return(nil)
	mockClient.On("KVDelete", mock.AnythingOfType("string")).Return(nil)

	ctx := context.Background()
	// ProcessCallback will fail at the token exchange (no real OAuth server),
	// but we can verify it gets past session validation and attempts to create
	// an OAuth config -- which means the static creds were successfully
	// re-derived from the config lookup.
	result, err := manager.ProcessCallback(ctx, userID, state, "auth-code", "")

	require.Error(t, err)
	require.Nil(t, result)
	require.Contains(t, err.Error(), "failed to exchange code for token")
}

// A server removed while its sign-in was in flight fails the callback before
// any code exchange or client registration.
func TestProcessCallback_FailsWhenLookupMissesServer(t *testing.T) {
	lookup := func(_ string) (ServerConfig, bool) {
		return ServerConfig{}, false
	}

	manager, mockClient := setupTestOAuthManagerFull(t, lookup, &http.Client{})

	userID := "user123"
	state := "test-state"
	serverID := "removed-server"

	session := &OAuthSession{
		UserID:            userID,
		ServerID:          serverID,
		ServerURL:         "https://api.example.com",
		ServerMetadataURL: "",
		CodeVerifier:      "test-verifier",
		State:             state,
		StaticClientID:    "some-client-id",
		CreatedAt:         time.Now(),
		Issuer:            "https://api.example.com",
		AuthServerURL:     "https://api.example.com",
		TokenEndpoint:     "https://api.example.com/token",
		ClientID:          "some-client-id",
	}

	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.OAuthSession")).Run(func(args mock.Arguments) {
		sess := args.Get(1).(*OAuthSession)
		*sess = *session
	}).Return(nil)
	mockClient.On("KVDelete", mock.AnythingOfType("string")).Return(nil)

	ctx := context.Background()
	result, err := manager.ProcessCallback(ctx, userID, state, "auth-code", "")

	require.Error(t, err)
	require.Nil(t, result)
	require.Contains(t, err.Error(), "configuration changed during sign-in")
	mockClient.AssertNotCalled(t, "KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.ClientCredentials"))
}
