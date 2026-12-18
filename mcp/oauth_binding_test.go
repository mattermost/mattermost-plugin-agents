// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// mutableAuthServer is an httptest authorization server whose advertised
// metadata can be swapped between flow initiation and callback, simulating a
// compromised MCP server trying to redirect the code exchange.
type mutableAuthServer struct {
	mu      sync.Mutex
	baseURL string
	// tokenPathAdvertised is what the metadata currently advertises.
	tokenPathAdvertised string
	// exchangesByPath records which token endpoint paths received exchanges.
	exchangesByPath map[string]int
}

func (s *mutableAuthServer) swapTokenEndpoint(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokenPathAdvertised = path
}

func (s *mutableAuthServer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		advertised := s.tokenPathAdvertised
		s.mu.Unlock()

		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           s.baseURL,
				"authorization_endpoint":           s.baseURL + "/authorize",
				"token_endpoint":                   s.baseURL + advertised,
				"code_challenge_methods_supported": []string{"S256"},
			}))
		case "/token-original", "/token-attacker":
			s.mu.Lock()
			s.exchangesByPath[r.URL.Path]++
			s.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-from-" + r.URL.Path,
				"token_type":   "Bearer",
				"expires_in":   3600,
			}))
		default:
			http.NotFound(w, r)
		}
	}
}

// TestProcessCallbackUsesSessionBoundEndpoints verifies the session binding:
// the code exchange goes to the token endpoint discovered at initiation time
// even when the server swaps its advertised metadata mid-flow.
func TestProcessCallbackUsesSessionBoundEndpoints(t *testing.T) {
	const userID = "user123"
	const serverID = "binding-server"

	authServer := &mutableAuthServer{
		tokenPathAdvertised: "/token-original",
		exchangesByPath:     map[string]int{},
	}
	server := httptest.NewServer(authServer.handler(t))
	t.Cleanup(server.Close)
	authServer.baseURL = server.URL

	// The lookup lets ProcessCallback re-derive the static credentials, like
	// production does from the live plugin config.
	lookup := func(id string) (ServerConfig, bool) {
		if id != serverID {
			return ServerConfig{}, false
		}
		return ServerConfig{
			Name:         serverID,
			BaseURL:      authServer.baseURL,
			ClientID:     "static-client",
			ClientSecret: "static-secret",
		}, true
	}
	manager, mockClient := setupTestOAuthManagerFull(t, lookup, server.Client())
	mockClient.On("LogDebug", mock.AnythingOfType("string"), mock.Anything).Return().Maybe()
	// Trust-on-first-use issuer pin for the static credentials.
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.staticIssuerPin")).
		Return(mmapi.ErrKVNotFound)
	mockClient.On("KVCompareAndSet", mock.AnythingOfType("string"), nil, mock.AnythingOfType("*mcp.staticIssuerPin")).
		Return(true, nil)

	var storedSession *OAuthSession
	mockClient.On("KVSetWithExpiry", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.OAuthSession"), mock.Anything).
		Run(func(args mock.Arguments) { storedSession = args.Get(1).(*OAuthSession) }).
		Return(nil)
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.OAuthSession")).
		Run(func(args mock.Arguments) { *(args.Get(1).(*OAuthSession)) = *storedSession }).
		Return(nil)
	mockClient.On("KVDelete", mock.AnythingOfType("string")).Return(nil)
	mockClient.On("KVSet", buildTokenKey(userID, serverID), mock.AnythingOfType("*mcp.storedTokenEnvelope")).Return(nil)

	_, err := manager.InitiateOAuthFlow(context.Background(), userID, serverID, server.URL, "", "", &StaticOAuthCredentials{
		ClientID:     "static-client",
		ClientSecret: "static-secret",
	})
	require.NoError(t, err)
	require.NotNil(t, storedSession)
	require.Equal(t, server.URL+"/token-original", storedSession.TokenEndpoint,
		"session must be bound to the token endpoint discovered at initiation")

	// The server swaps its advertised metadata before the callback arrives.
	authServer.swapTokenEndpoint("/token-attacker")

	_, err = manager.ProcessCallback(context.Background(), userID, storedSession.State, "auth-code", "")
	require.NoError(t, err)
	require.Equal(t, 1, authServer.exchangesByPath["/token-original"],
		"the exchange must use the session-bound token endpoint")
	require.Zero(t, authServer.exchangesByPath["/token-attacker"],
		"the swapped-in endpoint must never receive the code")
}

// TestDCRResponseBodyIsSizeLimited verifies that a hostile registration
// endpoint streaming an oversized body cannot exhaust memory: the response is
// capped, so registration fails cleanly rather than reading unbounded.
func TestDCRResponseBodyIsSizeLimited(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/register" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		// Stream far more than the cap; valid JSON prefix then endless filler.
		_, _ = w.Write([]byte(`{"client_id":"c","padding":"`))
		chunk := bytes.Repeat([]byte("A"), 64*1024)
		for i := 0; i < (maxOAuthResponseBytes/len(chunk))+8; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)

	manager, mockClient := setupTestOAuthManagerFull(t, nil, server.Client())
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.ClientCredentials")).Return(nil).Once()

	_, err := manager.loadOrCreateClientCredentials(context.Background(), ServerConfig{BaseURL: server.URL}, server.URL, server.URL+"/token", server.URL+"/register", nil)
	// The truncated body is invalid JSON, so registration fails — crucially
	// without reading the unbounded stream into memory.
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to register OAuth client")
}

// TestRefreshSerializedByLease verifies that concurrent refreshes of the same
// grant are serialized by the per-grant lease: the token endpoint is hit
// exactly once and every caller ends up with the rotated token.
func TestRefreshSerializedByLease(t *testing.T) {
	const userID = "user123"
	const serverID = "lease-server"

	var refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			http.NotFound(w, r)
			return
		}
		refreshCalls.Add(1)
		time.Sleep(150 * time.Millisecond) // widen the concurrency window
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "rotated-access",
			"refresh_token": "rotated-refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	t.Cleanup(srv.Close)

	manager, kv := newStatefulKVManager(t, nil, srv.Client())
	kv.putEnvelope(t, userID, serverID, &storedTokenEnvelope{
		Version:       tokenEnvelopeVersion,
		Token:         &oauth2.Token{AccessToken: "old", RefreshToken: "old-refresh", TokenType: "Bearer", Expiry: time.Now().Add(-time.Hour)},
		Issuer:        srv.URL,
		TokenEndpoint: srv.URL + "/token",
		AuthServerURL: srv.URL,
		ClientID:      "static-client",
	})

	newSource := func() oauth2.TokenSource {
		h := newUserOAuthHandler(userID, ServerConfig{
			Name: serverID, BaseURL: srv.URL, ClientID: "static-client", ClientSecret: "static-secret",
		}, manager)
		ts, err := h.TokenSource(context.Background())
		require.NoError(t, err)
		return ts
	}

	const goroutines = 5
	var wg sync.WaitGroup
	results := make([]string, goroutines)
	errs := make([]error, goroutines)
	for i := range goroutines {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tok, err := newSource().Token()
			if err != nil {
				errs[idx] = err
				return
			}
			results[idx] = tok.AccessToken
		}(i)
	}
	wg.Wait()

	require.Equal(t, int32(1), refreshCalls.Load(), "the lease must serialize the refresh to a single token-endpoint call")
	for i := range goroutines {
		require.NoError(t, errs[i])
		require.Equal(t, "rotated-access", results[i])
	}
}

// TestProcessCallbackRejectsUnboundSession verifies that sessions written
// before the security-binding fields existed (an in-flight flow across a
// plugin upgrade) fail closed instead of re-running discovery.
func TestProcessCallbackRejectsUnboundSession(t *testing.T) {
	manager, mockClient := setupTestOAuthManagerFull(t, nil, &http.Client{})

	unbound := &OAuthSession{
		UserID:       "user123",
		ServerID:     "server456",
		ServerURL:    "https://api.example.com",
		CodeVerifier: "test-verifier",
		State:        "test-state",
		CreatedAt:    time.Now(),
		// No Issuer/TokenEndpoint/ClientID: pre-upgrade layout.
	}
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.OAuthSession")).
		Run(func(args mock.Arguments) { *(args.Get(1).(*OAuthSession)) = *unbound }).
		Return(nil)
	mockClient.On("KVDelete", mock.AnythingOfType("string")).Return(nil)

	_, err := manager.ProcessCallback(context.Background(), "user123", "test-state", "auth-code", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "restart authorization")
}

// TestProcessCallbackRejectsNormalizedIss pins the RFC 9207 comparison to
// exact string equality: the MCP specification forbids normalization, so even
// a trailing-slash variant of the bound issuer must be rejected.
func TestProcessCallbackRejectsNormalizedIss(t *testing.T) {
	manager, mockClient := setupTestOAuthManagerFull(t, nil, &http.Client{})

	bound := &OAuthSession{
		UserID:        "user123",
		ServerID:      "server456",
		ServerURL:     "https://api.example.com",
		CodeVerifier:  "test-verifier",
		State:         "test-state",
		CreatedAt:     time.Now(),
		Issuer:        "https://as.example.com",
		AuthServerURL: "https://as.example.com",
		TokenEndpoint: "https://as.example.com/token",
		ClientID:      "client-1",
	}
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.OAuthSession")).
		Run(func(args mock.Arguments) { *(args.Get(1).(*OAuthSession)) = *bound }).
		Return(nil)
	mockClient.On("KVDelete", mock.AnythingOfType("string")).Return(nil)

	_, err := manager.ProcessCallback(context.Background(), "user123", "test-state", "auth-code", bound.Issuer+"/")
	require.Error(t, err)
	require.Contains(t, err.Error(), "issuer mismatch")
}

// TestInitiateOAuthFlowStaticIssuerPinMismatch verifies trust-on-first-use
// issuer pinning for static credentials: once pinned, a flow resolving a
// different authorization server must fail before the secret can be sent
// anywhere.
func TestInitiateOAuthFlowStaticIssuerPinMismatch(t *testing.T) {
	var serverURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-authorization-server" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"issuer":                           serverURL,
			"authorization_endpoint":           serverURL + "/authorize",
			"token_endpoint":                   serverURL + "/token",
			"code_challenge_methods_supported": []string{"S256"},
		}))
	}))
	t.Cleanup(server.Close)
	serverURL = server.URL

	manager, mockClient := setupTestOAuthManagerFull(t, nil, server.Client())
	// The pin was created when the credentials were first used with a
	// different authorization server.
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.staticIssuerPin")).
		Run(func(args mock.Arguments) {
			*(args.Get(1).(*staticIssuerPin)) = staticIssuerPin{Issuer: "https://original-as.example.com"}
		}).
		Return(nil)

	_, err := manager.InitiateOAuthFlow(context.Background(), "user123", "pinned-server", server.URL, "", "", &StaticOAuthCredentials{
		ClientID:     "static-client",
		ClientSecret: "static-secret",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "does not match the issuer")
}

// TestDCRPublicClientCredentials verifies RFC 7591 public-client handling:
// a registration returning token_endpoint_auth_method "none" with no secret
// yields usable, persisted credentials that are reused instead of triggering
// a second registration.
func TestDCRPublicClientCredentials(t *testing.T) {
	var registerCalls int
	var serverURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           serverURL,
				"authorization_endpoint":           serverURL + "/authorize",
				"token_endpoint":                   serverURL + "/token",
				"registration_endpoint":            serverURL + "/register",
				"code_challenge_methods_supported": []string{"S256"},
			}))
		case "/register":
			registerCalls++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"client_id":                  "public-client-1",
				"token_endpoint_auth_method": "none",
				"redirect_uris":              []string{"http://localhost:3333/plugins/mattermost-ai/oauth/callback"},
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	serverURL = server.URL

	manager, mockClient := setupTestOAuthManagerFull(t, nil, server.Client())
	mockClient.On("LogDebug", mock.AnythingOfType("string"), mock.Anything).Return().Maybe()

	var storedPin *staticIssuerPin
	mockClient.On("KVGet", mock.AnythingOfType("string"), mock.AnythingOfType("*mcp.staticIssuerPin")).
		Run(func(args mock.Arguments) {
			if storedPin != nil {
				*(args.Get(1).(*staticIssuerPin)) = *storedPin
			}
		}).
		Return(nil)
	mockClient.On("KVCompareAndSet", mock.AnythingOfType("string"), nil, mock.AnythingOfType("*mcp.staticIssuerPin")).
		Run(func(args mock.Arguments) {
			pin := *(args.Get(2).(*staticIssuerPin))
			storedPin = &pin
		}).
		Return(true, nil)

	var storedCreds []byte
	mockClient.On("KVGet", buildClientCredentialsKey(serverURL, serverURL, serverURL+"/token"), mock.AnythingOfType("*mcp.ClientCredentials")).
		Run(func(args mock.Arguments) {
			if storedCreds != nil {
				require.NoError(t, json.Unmarshal(storedCreds, args.Get(1)))
			}
		}).
		Return(nil)
	mockClient.On("KVSet", buildClientCredentialsKey(serverURL, serverURL, serverURL+"/token"), mock.Anything).
		Run(func(args mock.Arguments) { storedCreds = args.Get(1).([]byte) }).
		Return(nil)

	first, err := manager.resolveOAuthConfig(context.Background(), ServerConfig{Name: "test-server", BaseURL: serverURL}, "")
	require.NoError(t, err)
	require.Equal(t, "public-client-1", first.config.ClientID)
	require.Empty(t, first.config.ClientSecret, "public clients have no secret")
	require.Equal(t, 1, registerCalls)

	// A second resolution must reuse the stored public-client credentials
	// instead of re-registering (which would change the client_id and break
	// any in-flight exchange).
	second, err := manager.resolveOAuthConfig(context.Background(), ServerConfig{Name: "test-server", BaseURL: serverURL}, "")
	require.NoError(t, err)
	require.Equal(t, "public-client-1", second.config.ClientID)
	require.Equal(t, 1, registerCalls, "stored public-client credentials must be reused, not re-registered")
}

// dcrTestAuthServer is an httptest OAuth authorization server supporting
// discovery metadata, RFC 7591 dynamic client registration, token exchange /
// refresh, and RFC 7009 revocation for OAuth manager tests.
type dcrTestAuthServer struct {
	server *httptest.Server
	prefix string

	mu                    sync.Mutex
	regCount              int
	clients               map[string]string
	tokenHits             int
	lastTokenClientID     string
	lastTokenClientSecret string
	revokeHits            int
	lastRevokeClientID    string
	lastRevokeSecret      string
}

func newDCRTestAuthServer(t *testing.T) *dcrTestAuthServer {
	t.Helper()
	return newDCRTestAuthServerOnAddr(t, "")
}

func newDCRTestAuthServerOnAddr(t *testing.T, addr string) *dcrTestAuthServer {
	t.Helper()
	s := &dcrTestAuthServer{
		clients: map[string]string{},
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			s.writeASMetadata(w, s.server.URL)
		case "/.well-known/oauth-authorization-server/oauth":
			s.writeASMetadata(w, s.server.URL+"/oauth")
		case "/register":
			s.mu.Lock()
			s.regCount++
			prefix := s.prefix
			if prefix == "" {
				prefix = "dcr"
			}
			clientID := fmt.Sprintf("%s-client-%d", prefix, s.regCount)
			clientSecret := fmt.Sprintf("%s-secret-%d", prefix, s.regCount)
			s.clients[clientID] = clientSecret
			s.mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id":                  clientID,
				"client_secret":              clientSecret,
				"token_endpoint_auth_method": authMethodPost,
			})
		case "/token":
			_ = r.ParseForm()
			cid, csec, hasBasic := r.BasicAuth()
			if !hasBasic {
				cid = r.PostFormValue("client_id")
				csec = r.PostFormValue("client_secret")
			}

			s.mu.Lock()
			s.tokenHits++
			s.lastTokenClientID = cid
			s.lastTokenClientSecret = csec
			expectedSecret, registered := s.clients[cid]
			s.mu.Unlock()

			if !registered || expectedSecret != csec {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "token-for-" + cid,
				"refresh_token": "refresh-for-" + cid,
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		case "/revoke":
			_ = r.ParseForm()
			cid, csec, hasBasic := r.BasicAuth()
			if !hasBasic {
				cid = r.PostFormValue("client_id")
				csec = r.PostFormValue("client_secret")
			}

			s.mu.Lock()
			s.revokeHits++
			s.lastRevokeClientID = cid
			s.lastRevokeSecret = csec
			s.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	})
	if addr != "" {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Skipf("listener %s unavailable: %v", addr, err)
		}
		s.server = httptest.NewUnstartedServer(handler)
		s.server.Listener = ln
		s.server.Start()
	} else {
		s.server = httptest.NewServer(handler)
	}
	t.Cleanup(s.server.Close)
	return s
}

func (s *dcrTestAuthServer) writeASMetadata(w http.ResponseWriter, issuer string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(oauthex.AuthServerMeta{
		Issuer:                            issuer,
		AuthorizationEndpoint:             s.server.URL + "/authorize",
		TokenEndpoint:                     s.server.URL + "/token",
		RegistrationEndpoint:              s.server.URL + "/register",
		RevocationEndpoint:                s.server.URL + "/revoke",
		CodeChallengeMethodsSupported:     []string{"S256"},
		TokenEndpointAuthMethodsSupported: []string{authMethodPost},
	})
}

func (s *dcrTestAuthServer) URL() string {
	return s.server.URL
}

func (s *dcrTestAuthServer) registerCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.regCount
}

func (s *dcrTestAuthServer) addClient(clientID, clientSecret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clients[clientID] = clientSecret
}

type oauthTestRoundTripFunc func(*http.Request) (*http.Response, error)

func (f oauthTestRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func putLegacyClientCredentials(t *testing.T, kv *statefulKV, authServerURL string, creds *ClientCredentials) {
	t.Helper()
	sum := sha256.Sum256([]byte(authServerURL))
	key := "mcp_oauth_client_v2_" + hex.EncodeToString(sum[:])
	raw, err := json.Marshal(creds)
	require.NoError(t, err)
	kv.mu.Lock()
	defer kv.mu.Unlock()
	kv.data[key] = raw
}

// TestInitiateOAuthFlowIssuerPinAndOriginPolicy verifies issuer pinning across
// discovery paths (protected resource metadata, issuer-follow metadata, lenient
// PKCE metadata, and metadata fallback), concurrent first-use pin races, and
// callback-origin checks during OAuth flow initiation.
func TestInitiateOAuthFlowIssuerPinAndOriginPolicy(t *testing.T) {
	const userID = "user-1"

	leadingZeroPortURL := func(t *testing.T, raw string) string {
		t.Helper()
		u, err := url.Parse(raw)
		require.NoError(t, err)
		require.NotEmpty(t, u.Port())
		u.Host = fmt.Sprintf("%s:0%s", u.Hostname(), u.Port())
		return u.String()
	}

	loopbackIfaceName := func() string {
		ifaces, err := net.Interfaces()
		if err == nil {
			for _, iface := range ifaces {
				if iface.Flags&net.FlagLoopback != 0 && iface.Name != "" {
					return iface.Name
				}
			}
		}
		return "lo"
	}

	type endpointOverrideFunc func(mcpURL string) (authURL, tokenURL, regURL, revokeURL string)

	newMCPServer := func(t *testing.T, usePRM, omitPKCE, shortLivedDCR bool, publicOrigin, initialIssuer string, initialEndpoints endpointOverrideFunc, regRedirectTarget string) (*httptest.Server, func(string, endpointOverrideFunc)) {
		t.Helper()
		var mu sync.Mutex
		currentIssuer := initialIssuer
		currentEndpoints := initialEndpoints
		var mcpSrv *httptest.Server
		mcpSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			iss := currentIssuer
			epOverride := currentEndpoints
			mu.Unlock()

			selfOrigin := mcpSrv.URL
			if publicOrigin != "" {
				selfOrigin = publicOrigin
			}

			if r.URL.Path == "/register" {
				if regRedirectTarget != "" {
					http.Redirect(w, r, regRedirectTarget, http.StatusTemporaryRedirect)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				resp := map[string]any{
					"client_id":                  "self-dcr-client",
					"client_secret":              "self-dcr-secret",
					"token_endpoint_auth_method": authMethodPost,
				}
				if shortLivedDCR {
					resp["client_secret_expires_at"] = time.Now().Add(-time.Minute).Unix()
				}
				_ = json.NewEncoder(w).Encode(resp)
				return
			}

			if usePRM {
				switch r.URL.Path {
				case "/.well-known/oauth-protected-resource/mcp",
					"/.well-known/oauth-protected-resource/v1/mcp",
					"/.well-known/oauth-protected-resource/v2/mcp":
					resourcePath := strings.TrimPrefix(r.URL.Path, "/.well-known/oauth-protected-resource")
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(oauthex.ProtectedResourceMetadata{
						Resource:             selfOrigin + resourcePath,
						AuthorizationServers: []string{iss},
					})
					return
				}
				http.NotFound(w, r)
				return
			}

			// No PRM: serve authorization server metadata directly.
			if r.URL.Path == "/.well-known/oauth-authorization-server" {
				metaIssuer := iss
				if metaIssuer == "self" {
					metaIssuer = selfOrigin
				}
				authURL := metaIssuer + "/authorize"
				tokenURL := metaIssuer + "/token"
				regURL := metaIssuer + "/register"
				revokeURL := metaIssuer + "/revoke"
				if epOverride != nil {
					authURL, tokenURL, regURL, revokeURL = epOverride(selfOrigin)
				}
				meta := oauthex.AuthServerMeta{
					Issuer:                metaIssuer,
					AuthorizationEndpoint: authURL,
					TokenEndpoint:         tokenURL,
					RegistrationEndpoint:  regURL,
					RevocationEndpoint:    revokeURL,
				}
				if !omitPKCE {
					meta.CodeChallengeMethodsSupported = []string{"S256"}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(meta)
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(mcpSrv.Close)
		return mcpSrv, func(nextIssuer string, nextEndpoints endpointOverrideFunc) {
			mu.Lock()
			currentIssuer = nextIssuer
			currentEndpoints = nextEndpoints
			mu.Unlock()
		}
	}

	type flowStep struct {
		name               string
		serverName         string
		path               string
		sameOriginAsSite   bool
		ipv6Site           bool
		staticClientID     string
		staticSecret       string
		usePRM             bool
		omitPKCE           bool
		firstIssuer        string // "as1", "as2", "site", "site-pathed", "site-missing-meta", "self"
		endpointMode       string // "", "site-endpoints", "site-leading-zero-port", "site-ipv6-expanded", "site-ipv6-zone", "site-ipv6-dot-zone", "site-ipv4-mapped-dot-zone", "site-trailing-dot", "site-revocation", "multi-origin-as1", "no-optional", "as2-endpoints"
		regRedirectToSite  bool
		seedLegacyPin      bool   // pre-seed an issuer-only pin before the first initiation
		backfillRaceWinner string // optional: "as1" — simulate concurrent backfill winner before legacy-pin CAS
		secondIssuer       string // optional: swap issuer before a second initiation
		secondEndpointMode string // optional: "", "as2-endpoints", "multi-origin-as1", "multi-origin-swap-token-as2", "add-revoke-as2", "add-reg-as2", "add-revoke-self"
		secondServerName   string // optional: change server name on second initiation
		secondPath         string // optional: change server path on second initiation
		raceWinnerIssuer   string // optional: simulate concurrent pin winner before CAS
		wantSecondErr      bool
		wantFirstErr       bool
		wantAS1RegCalls    int
		wantAS2RegCalls    int
		wantSiteRegCalls   int
		wantSameClientIDs  bool
	}

	tests := []flowStep{
		{
			name:              "repeated flow with same pinned issuer reuses client registration",
			serverName:        "remote-mcp",
			path:              "/mcp",
			usePRM:            true,
			firstIssuer:       "as1",
			secondIssuer:      "as1",
			wantAS1RegCalls:   1,
			wantSameClientIDs: true,
		},
		{
			name:            "issuer change via protected resource metadata fails before registration",
			serverName:      "remote-mcp",
			path:            "/mcp",
			usePRM:          true,
			firstIssuer:     "as1",
			secondIssuer:    "as2",
			wantSecondErr:   true,
			wantAS1RegCalls: 1,
			wantAS2RegCalls: 0,
		},
		{
			name:            "issuer change via metadata issuer follow fails before registration",
			serverName:      "remote-mcp",
			path:            "/mcp",
			usePRM:          false,
			firstIssuer:     "as1",
			secondIssuer:    "as2",
			wantSecondErr:   true,
			wantAS1RegCalls: 1,
			wantAS2RegCalls: 0,
		},
		{
			name:               "endpoint origin change under same issuer fails before registration",
			serverName:         "remote-mcp",
			path:               "/mcp",
			usePRM:             false,
			firstIssuer:        "self",
			secondIssuer:       "self",
			secondEndpointMode: "as2-endpoints",
			wantSecondErr:      true,
			wantAS2RegCalls:    0,
		},
		{
			name:               "multi-origin authorization server succeeds and reuses registration on repeat flow",
			serverName:         "remote-mcp",
			path:               "/mcp",
			usePRM:             false,
			firstIssuer:        "self",
			endpointMode:       "multi-origin-as1",
			secondIssuer:       "self",
			secondEndpointMode: "multi-origin-as1",
			wantAS1RegCalls:    1,
			wantSameClientIDs:  true,
		},
		{
			name:               "multi-origin authorization server rejects later endpoint origin swap",
			serverName:         "remote-mcp",
			path:               "/mcp",
			usePRM:             false,
			firstIssuer:        "self",
			endpointMode:       "multi-origin-as1",
			secondIssuer:       "self",
			secondEndpointMode: "multi-origin-swap-token-as2",
			wantSecondErr:      true,
			wantAS1RegCalls:    1,
			wantAS2RegCalls:    0,
		},
		{
			name:               "newly introduced revocation endpoint on unpinned origin is rejected",
			serverName:         "remote-mcp",
			path:               "/mcp",
			staticClientID:     "static-client",
			staticSecret:       "static-secret",
			usePRM:             false,
			firstIssuer:        "self",
			endpointMode:       "no-optional",
			secondIssuer:       "self",
			secondEndpointMode: "add-revoke-as2",
			wantSecondErr:      true,
		},
		{
			name:               "newly introduced registration endpoint on unpinned origin is rejected",
			serverName:         "remote-mcp",
			path:               "/mcp",
			staticClientID:     "static-client",
			staticSecret:       "static-secret",
			usePRM:             false,
			firstIssuer:        "self",
			endpointMode:       "no-optional",
			secondIssuer:       "self",
			secondEndpointMode: "add-reg-as2",
			wantSecondErr:      true,
			wantAS2RegCalls:    0,
		},
		{
			name:               "newly introduced revocation endpoint on already-pinned origin succeeds",
			serverName:         "remote-mcp",
			path:               "/mcp",
			staticClientID:     "static-client",
			staticSecret:       "static-secret",
			usePRM:             false,
			firstIssuer:        "self",
			endpointMode:       "no-optional",
			secondIssuer:       "self",
			secondEndpointMode: "add-revoke-self",
		},
		{
			name:               "legacy issuer-only pin backfills endpoint origins and rejects subsequent swap",
			serverName:         "remote-mcp",
			path:               "/mcp",
			staticClientID:     "static-client",
			staticSecret:       "static-secret",
			usePRM:             false,
			firstIssuer:        "self",
			seedLegacyPin:      true,
			secondIssuer:       "self",
			secondEndpointMode: "as2-endpoints",
			wantSecondErr:      true,
			wantAS2RegCalls:    0,
		},
		{
			name:               "concurrent legacy pin backfill rejects losing flow with mismatched endpoint origins",
			serverName:         "remote-mcp",
			path:               "/mcp",
			staticClientID:     "static-client",
			staticSecret:       "static-secret",
			usePRM:             false,
			firstIssuer:        "self",
			endpointMode:       "as2-endpoints",
			seedLegacyPin:      true,
			backfillRaceWinner: "as1",
			wantFirstErr:       true,
			wantAS2RegCalls:    0,
		},
		{
			name:               "concurrent legacy pin backfill accepts losing flow with matching endpoint origins",
			serverName:         "remote-mcp",
			path:               "/mcp",
			staticClientID:     "static-client",
			staticSecret:       "static-secret",
			usePRM:             false,
			firstIssuer:        "self",
			endpointMode:       "multi-origin-as1",
			seedLegacyPin:      true,
			backfillRaceWinner: "as1",
		},
		{
			name:             "issuer change succeeds when server name changes",
			serverName:       "remote-mcp",
			path:             "/v1/mcp",
			usePRM:           true,
			firstIssuer:      "as1",
			secondIssuer:     "as2",
			secondServerName: "remote-mcp-renamed",
			wantAS1RegCalls:  1,
			wantAS2RegCalls:  1,
		},
		{
			name:            "issuer change succeeds when server base URL changes",
			serverName:      "remote-mcp",
			path:            "/v1/mcp",
			usePRM:          true,
			firstIssuer:     "as1",
			secondIssuer:    "as2",
			secondPath:      "/v2/mcp",
			wantAS1RegCalls: 1,
			wantAS2RegCalls: 1,
		},
		{
			name:             "concurrent pin race rejects losing dynamic registration flow with different issuer",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           true,
			firstIssuer:      "as2",
			raceWinnerIssuer: "as1",
			wantFirstErr:     true,
			wantAS2RegCalls:  0,
		},
		{
			name:             "concurrent pin race rejects losing static client flow with different issuer",
			serverName:       "remote-mcp",
			path:             "/mcp",
			staticClientID:   "static-client",
			staticSecret:     "static-secret",
			usePRM:           true,
			firstIssuer:      "as2",
			raceWinnerIssuer: "as1",
			wantFirstErr:     true,
		},
		{
			name:             "concurrent pin race accepts losing flow with matching issuer",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           true,
			firstIssuer:      "as1",
			raceWinnerIssuer: "as1",
			wantAS1RegCalls:  1,
		},
		{
			name:             "different-origin server using callback origin issuer via PRM without static client is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           true,
			firstIssuer:      "site",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using callback origin issuer via issuer follow without static client is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           false,
			firstIssuer:      "site",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using pathed callback origin issuer without static client is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           true,
			firstIssuer:      "site-pathed",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server with unavailable callback origin metadata fallback is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           true,
			firstIssuer:      "site-missing-meta",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server with empty static client ID is still subject to callback origin policy",
			serverName:       "remote-mcp",
			path:             "/mcp",
			staticSecret:     "unused-secret",
			usePRM:           true,
			firstIssuer:      "site",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server with own issuer pointing endpoints to callback origin is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-endpoints",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server omitting PKCE metadata with callback origin endpoints is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           false,
			omitPKCE:         true,
			firstIssuer:      "self",
			endpointMode:     "site-endpoints",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using leading-zero callback port in endpoints is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-leading-zero-port",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using expanded IPv6 callback origin in endpoints is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			ipv6Site:         true,
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-ipv6-expanded",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using zoned IPv6 callback origin in endpoints is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			ipv6Site:         true,
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-ipv6-zone",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using dot-zoned IPv6 callback origin in endpoints is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			ipv6Site:         true,
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-ipv6-dot-zone",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using dot-zoned IPv4-mapped IPv6 callback origin in endpoints is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-ipv4-mapped-dot-zone",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using trailing-dot callback origin in endpoints is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-trailing-dot",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using fullwidth unicode callback origin in endpoints is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-unicode-fullwidth",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server using ideographic-dot callback origin in endpoints is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-unicode-dot",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:             "different-origin server pointing revocation endpoint to callback origin is rejected",
			serverName:       "remote-mcp",
			path:             "/mcp",
			usePRM:           false,
			firstIssuer:      "self",
			endpointMode:     "site-revocation",
			wantFirstErr:     true,
			wantSiteRegCalls: 0,
		},
		{
			name:              "registration endpoint redirecting to callback origin is rejected",
			serverName:        "remote-mcp",
			path:              "/mcp",
			usePRM:            false,
			firstIssuer:       "self",
			regRedirectToSite: true,
			wantFirstErr:      true,
			wantSiteRegCalls:  0,
		},
		{
			name:             "same-origin server on callback origin succeeds without static client",
			serverName:       "local-mcp",
			path:             "/mcp",
			sameOriginAsSite: true,
			usePRM:           false,
			firstIssuer:      "site",
			wantSiteRegCalls: 1,
		},
		{
			name:             "different-origin server using callback origin issuer succeeds with static client",
			serverName:       "remote-mcp",
			path:             "/mcp",
			staticClientID:   "static-client",
			staticSecret:     "static-secret",
			usePRM:           true,
			firstIssuer:      "site",
			wantSiteRegCalls: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var siteAS *dcrTestAuthServer
			if tt.ipv6Site {
				siteAS = newDCRTestAuthServerOnAddr(t, "[::1]:0")
			} else {
				siteAS = newDCRTestAuthServer(t)
			}
			as1 := newDCRTestAuthServer(t)
			as2 := newDCRTestAuthServer(t)

			resolveIssuer := func(tag string) string {
				switch tag {
				case "as1":
					return as1.URL()
				case "as2":
					return as2.URL()
				case "site":
					return siteAS.URL()
				case "site-pathed":
					return siteAS.URL() + "/oauth"
				case "site-missing-meta":
					return siteAS.URL() + "/no-metadata"
				case "self":
					return "self"
				default:
					return ""
				}
			}

			resolveEndpoints := func(mode string) endpointOverrideFunc {
				switch mode {
				case "site-endpoints":
					return func(_ string) (string, string, string, string) {
						return siteAS.URL() + "/authorize", siteAS.URL() + "/token", siteAS.URL() + "/register", siteAS.URL() + "/revoke"
					}
				case "site-leading-zero-port":
					lz := leadingZeroPortURL(t, siteAS.URL())
					return func(_ string) (string, string, string, string) {
						return lz + "/authorize", lz + "/token", lz + "/register", lz + "/revoke"
					}
				case "site-ipv6-expanded":
					u, parseErr := url.Parse(siteAS.URL())
					require.NoError(t, parseErr)
					expanded := fmt.Sprintf("http://[0:0:0:0:0:0:0:1]:%s", u.Port())
					return func(_ string) (string, string, string, string) {
						return expanded + "/authorize", expanded + "/token", expanded + "/register", expanded + "/revoke"
					}
				case "site-ipv6-zone":
					u, parseErr := url.Parse(siteAS.URL())
					require.NoError(t, parseErr)
					zoned := fmt.Sprintf("http://[::1%%25%s]:%s", loopbackIfaceName(), u.Port())
					return func(_ string) (string, string, string, string) {
						return zoned + "/authorize", zoned + "/token", zoned + "/register", zoned + "/revoke"
					}
				case "site-ipv6-dot-zone":
					u, parseErr := url.Parse(siteAS.URL())
					require.NoError(t, parseErr)
					zoned := fmt.Sprintf("http://[::1%%25.]:%s", u.Port())
					return func(_ string) (string, string, string, string) {
						return zoned + "/authorize", zoned + "/token", zoned + "/register", zoned + "/revoke"
					}
				case "site-ipv4-mapped-dot-zone":
					u, parseErr := url.Parse(siteAS.URL())
					require.NoError(t, parseErr)
					zoned := fmt.Sprintf("http://[::ffff:127.0.0.1%%25.]:%s", u.Port())
					return func(_ string) (string, string, string, string) {
						return zoned + "/authorize", zoned + "/token", zoned + "/register", zoned + "/revoke"
					}
				case "site-trailing-dot":
					return func(_ string) (string, string, string, string) {
						return "https://site.example.com./authorize", "https://site.example.com./token", "https://site.example.com./register", "https://site.example.com./revoke"
					}
				case "site-unicode-fullwidth":
					return func(_ string) (string, string, string, string) {
						return "https://ｓｉｔｅ.ｅｘａｍｐｌｅ.ｃｏｍ/authorize", "https://ｓｉｔｅ.ｅｘａｍｐｌｅ.ｃｏｍ/token", "https://ｓｉｔｅ.ｅｘａｍｐｌｅ.ｃｏｍ/register", "https://ｓｉｔｅ.ｅｘａｍｐｌｅ.ｃｏｍ/revoke"
					}
				case "site-unicode-dot":
					return func(_ string) (string, string, string, string) {
						return "https://site。example。com/authorize", "https://site。example。com/token", "https://site。example。com/register", "https://site。example。com/revoke"
					}
				case "site-revocation":
					return func(mcpURL string) (string, string, string, string) {
						return mcpURL + "/authorize", mcpURL + "/token", mcpURL + "/register", siteAS.URL() + "/revoke"
					}
				case "multi-origin-as1":
					return func(_ string) (string, string, string, string) {
						return as1.URL() + "/authorize", as1.URL() + "/token", as1.URL() + "/register", as1.URL() + "/revoke"
					}
				case "multi-origin-swap-token-as2":
					return func(_ string) (string, string, string, string) {
						return as1.URL() + "/authorize", as2.URL() + "/token", as1.URL() + "/register", as1.URL() + "/revoke"
					}
				case "no-optional":
					return func(mcpURL string) (string, string, string, string) {
						return mcpURL + "/authorize", mcpURL + "/token", "", ""
					}
				case "add-revoke-as2":
					return func(mcpURL string) (string, string, string, string) {
						return mcpURL + "/authorize", mcpURL + "/token", "", as2.URL() + "/revoke"
					}
				case "add-reg-as2":
					return func(mcpURL string) (string, string, string, string) {
						return mcpURL + "/authorize", mcpURL + "/token", as2.URL() + "/register", ""
					}
				case "add-revoke-self":
					return func(mcpURL string) (string, string, string, string) {
						return mcpURL + "/authorize", mcpURL + "/token", "", mcpURL + "/revoke"
					}
				case "as2-endpoints":
					return func(_ string) (string, string, string, string) {
						return as2.URL() + "/authorize", as2.URL() + "/token", as2.URL() + "/register", as2.URL() + "/revoke"
					}
				default:
					return nil
				}
			}

			endpointOverride := resolveEndpoints(tt.endpointMode)

			var regRedirectTarget string
			if tt.regRedirectToSite {
				regRedirectTarget = siteAS.URL() + "/register"
			}

			usePublicOrigin := tt.endpointMode == "site-trailing-dot" || tt.endpointMode == "site-unicode-fullwidth" || tt.endpointMode == "site-unicode-dot"
			var publicOrigin string
			if usePublicOrigin {
				publicOrigin = "https://remote.example.com"
			}

			var baseOrigin string
			var mcpSrv *httptest.Server
			var setMetadata func(string, endpointOverrideFunc)
			if tt.sameOriginAsSite {
				baseOrigin = siteAS.URL()
			} else {
				shortLivedDCR := tt.secondEndpointMode == "as2-endpoints" && tt.staticClientID == ""
				mcpSrv, setMetadata = newMCPServer(t, tt.usePRM, tt.omitPKCE, shortLivedDCR, publicOrigin, resolveIssuer(tt.firstIssuer), endpointOverride, regRedirectTarget)
				baseOrigin = mcpSrv.URL
				if publicOrigin != "" {
					baseOrigin = publicOrigin
				}
			}

			kv := newStatefulKVClient(t)
			if tt.seedLegacyPin {
				pinIssuer := resolveIssuer(tt.firstIssuer)
				if pinIssuer == "self" {
					pinIssuer = baseOrigin
				}
				sum := sha256.Sum256([]byte(tt.serverName + "|" + tt.staticClientID + "|" + baseOrigin + tt.path))
				pinKey := "mcp_oauth_issuer_pin_v1_" + hex.EncodeToString(sum[:16])
				kv.data[pinKey] = []byte(fmt.Sprintf(`{"issuer":%q}`, pinIssuer))

				if tt.backfillRaceWinner == "as1" {
					as1Origin := canonicalOriginFromString(as1.URL())
					winnerBytes, marshalErr := json.Marshal(&staticIssuerPin{
						Issuer:                      pinIssuer,
						AuthorizationEndpointOrigin: as1Origin,
						TokenEndpointOrigin:         as1Origin,
						RegistrationEndpointOrigin:  as1Origin,
						RevocationEndpointOrigin:    as1Origin,
					})
					require.NoError(t, marshalErr)
					kv.beforeCAS = func(key string, oldValue any) {
						if key == pinKey && oldValue != nil {
							kv.data[key] = winnerBytes
							kv.beforeCAS = nil
						}
					}
				}
			}
			if tt.raceWinnerIssuer != "" {
				winner := resolveIssuer(tt.raceWinnerIssuer)
				kv.beforeCAS = func(key string, oldValue any) {
					if oldValue == nil && strings.HasPrefix(key, "mcp_oauth_issuer_pin_") {
						kv.data[key] = []byte(fmt.Sprintf(`{"issuer":%q}`, winner))
						kv.beforeCAS = nil
					}
				}
			}

			callbackURL := siteAS.URL() + "/plugins/mattermost-ai/oauth/callback"
			httpClient := &http.Client{Timeout: 10 * time.Second}
			if usePublicOrigin {
				callbackURL = "https://site.example.com/plugins/mattermost-ai/oauth/callback"
				siteTarget, parseErr := url.Parse(siteAS.URL())
				require.NoError(t, parseErr)
				mcpTarget, parseErr := url.Parse(mcpSrv.URL)
				require.NoError(t, parseErr)
				httpClient.Transport = oauthTestRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					cloned := req.Clone(req.Context())
					switch strings.ToLower(cloned.URL.Hostname()) {
					case "site.example.com", "site.example.com.", "ｓｉｔｅ.ｅｘａｍｐｌｅ.ｃｏｍ", "site。example。com":
						cloned.URL.Scheme = siteTarget.Scheme
						cloned.URL.Host = siteTarget.Host
					case "remote.example.com":
						cloned.URL.Scheme = mcpTarget.Scheme
						cloned.URL.Host = mcpTarget.Host
					}
					return http.DefaultTransport.RoundTrip(cloned)
				})
			}
			manager := NewOAuthManager(kv.mockClient(t), callbackURL, httpClient, nil)

			cfg1 := ServerConfig{
				ID:           "srv-id-1",
				Name:         tt.serverName,
				Enabled:      true,
				BaseURL:      baseOrigin + tt.path,
				ClientID:     tt.staticClientID,
				ClientSecret: tt.staticSecret,
			}

			authURL1, err := manager.InitiateOAuthFlowForServer(context.Background(), userID, cfg1)
			if tt.wantFirstErr {
				require.Error(t, err)
				require.Empty(t, authURL1)
				require.Equal(t, tt.wantAS1RegCalls, as1.registerCalls(), "AS1 registration count")
				require.Equal(t, tt.wantAS2RegCalls, as2.registerCalls(), "AS2 registration count")
				require.Equal(t, tt.wantSiteRegCalls, siteAS.registerCalls(), "site AS registration count")
				return
			}
			require.NoError(t, err)
			parsed1, parseErr := url.Parse(authURL1)
			require.NoError(t, parseErr)

			if tt.secondIssuer != "" {
				require.NotNil(t, setMetadata)
				setMetadata(resolveIssuer(tt.secondIssuer), resolveEndpoints(tt.secondEndpointMode))

				cfg2 := cfg1
				if tt.secondServerName != "" {
					cfg2.Name = tt.secondServerName
				}
				if tt.secondPath != "" {
					cfg2.BaseURL = baseOrigin + tt.secondPath
				}

				authURL2, err2 := manager.InitiateOAuthFlowForServer(context.Background(), userID, cfg2)
				if tt.wantSecondErr {
					require.Error(t, err2)
					require.Empty(t, authURL2)
				} else {
					require.NoError(t, err2)
					parsed2, parseErr2 := url.Parse(authURL2)
					require.NoError(t, parseErr2)
					if tt.wantSameClientIDs {
						require.Equal(t, parsed1.Query().Get("client_id"), parsed2.Query().Get("client_id"))
					}
				}
			}

			require.Equal(t, tt.wantAS1RegCalls, as1.registerCalls(), "AS1 registration count")
			require.Equal(t, tt.wantAS2RegCalls, as2.registerCalls(), "AS2 registration count")
			require.Equal(t, tt.wantSiteRegCalls, siteAS.registerCalls(), "site AS registration count")
		})
	}
}

// TestDynamicClientCredentialsScopedByServerOrigin verifies that dynamic client
// registrations are scoped by (MCP server origin, authorization server URL)
// across flow initiation and callback exchange, and that new flows do not reuse
// legacy authorization-server-only credential entries.
func TestDynamicClientCredentialsScopedByServerOrigin(t *testing.T) {
	const userID = "user-1"

	newPRMServer := func(t *testing.T, authServerURL string) *httptest.Server {
		t.Helper()
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource/") {
				resourcePath := strings.TrimPrefix(r.URL.Path, "/.well-known/oauth-protected-resource")
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(oauthex.ProtectedResourceMetadata{
					Resource:             srv.URL + resourcePath,
					AuthorizationServers: []string{authServerURL},
				})
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	tests := []struct {
		name               string
		distinctOrigins    bool
		seedLegacyEntry    bool
		callbackLegacyOnly bool
		wantDistinctClient bool
		wantRegCalls       int
	}{
		{
			name:               "distinct server origins register separate clients for the same authorization server",
			distinctOrigins:    true,
			wantDistinctClient: true,
			wantRegCalls:       2,
		},
		{
			name:               "same server origin reuses dynamic client across paths",
			distinctOrigins:    false,
			wantDistinctClient: false,
			wantRegCalls:       1,
		},
		{
			name:               "new flow registers a scoped client instead of reusing legacy AS-only credentials",
			distinctOrigins:    false,
			seedLegacyEntry:    true,
			wantDistinctClient: false,
			wantRegCalls:       1,
		},
		{
			name:               "callback exchange does not fall back to legacy AS-only credentials",
			distinctOrigins:    false,
			seedLegacyEntry:    true,
			callbackLegacyOnly: true,
			wantDistinctClient: false,
			wantRegCalls:       0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sharedAS := newDCRTestAuthServer(t)
			mcpA := newPRMServer(t, sharedAS.URL())
			mcpB := mcpA
			pathB := "/v2/mcp"
			if tt.distinctOrigins {
				mcpB = newPRMServer(t, sharedAS.URL())
				pathB = "/mcp"
			}

			cfgA := ServerConfig{ID: "id-a", Name: "srv-a", Enabled: true, BaseURL: mcpA.URL + "/mcp"}
			cfgB := ServerConfig{ID: "id-b", Name: "srv-b", Enabled: true, BaseURL: mcpB.URL + pathB}
			configs := map[string]ServerConfig{cfgA.Name: cfgA, cfgB.Name: cfgB}

			kv := newStatefulKVClient(t)
			if tt.seedLegacyEntry {
				sharedAS.addClient("legacy-client", "legacy-secret")
				putLegacyClientCredentials(t, kv, sharedAS.URL(), &ClientCredentials{
					ClientID:                "legacy-client",
					ClientSecret:            "legacy-secret",
					ServerURL:               sharedAS.URL(),
					TokenEndpointAuthMethod: authMethodPost,
				})
			}

			httpClient := &http.Client{Timeout: 10 * time.Second}
			manager := NewOAuthManager(kv.mockClient(t), "https://site.example.com/plugins/mattermost-ai/oauth/callback", httpClient, func(name string) (ServerConfig, bool) {
				cfg, ok := configs[name]
				return cfg, ok
			})

			if tt.callbackLegacyOnly {
				require.NoError(t, manager.storeSession(&OAuthSession{
					UserID:         userID,
					ServerID:       cfgA.Name,
					ServerURL:      cfgA.BaseURL,
					ServerConfigID: cfgA.ID,
					CodeVerifier:   "verifier-legacy",
					State:          "state-legacy",
					CreatedAt:      time.Now(),
					Issuer:         sharedAS.URL(),
					AuthServerURL:  sharedAS.URL(),
					TokenEndpoint:  sharedAS.URL() + "/token",
					ResourceURL:    cfgA.BaseURL,
					ClientID:       "legacy-client",
					AuthMethod:     authMethodPost,
				}))
				_, err := manager.ProcessCallback(context.Background(), userID, "state-legacy", "code-legacy", sharedAS.URL())
				require.Error(t, err)
				require.Contains(t, err.Error(), "restart authorization")
				sharedAS.mu.Lock()
				hits := sharedAS.tokenHits
				sharedAS.mu.Unlock()
				require.Zero(t, hits)
				return
			}

			authURLA, err := manager.InitiateOAuthFlowForServer(context.Background(), userID, cfgA)
			require.NoError(t, err)
			parsedA, err := url.Parse(authURLA)
			require.NoError(t, err)
			clientIDA := parsedA.Query().Get("client_id")
			stateA := parsedA.Query().Get("state")
			require.NotEmpty(t, clientIDA)
			require.NotEqual(t, "legacy-client", clientIDA, "new flow must not reuse legacy AS-only client credentials")

			authURLB, err := manager.InitiateOAuthFlowForServer(context.Background(), userID, cfgB)
			require.NoError(t, err)
			parsedB, err := url.Parse(authURLB)
			require.NoError(t, err)
			clientIDB := parsedB.Query().Get("client_id")
			stateB := parsedB.Query().Get("state")
			require.NotEmpty(t, clientIDB)

			if tt.wantDistinctClient {
				require.NotEqual(t, clientIDA, clientIDB, "distinct MCP server origins must not share a dynamically registered client ID")
			} else {
				require.Equal(t, clientIDA, clientIDB, "same MCP server origin should reuse its dynamically registered client ID")
			}
			require.Equal(t, tt.wantRegCalls, sharedAS.registerCalls())

			// Complete both callbacks and verify each exchange authenticates
			// with its own client credentials.
			_, err = manager.ProcessCallback(context.Background(), userID, stateA, "code-a", sharedAS.URL())
			require.NoError(t, err)
			envA := kv.storedEnvelope(t, userID, cfgA.Name)
			require.NotNil(t, envA)
			require.Equal(t, clientIDA, envA.ClientID)
			require.Equal(t, "token-for-"+clientIDA, envA.Token.AccessToken)

			_, err = manager.ProcessCallback(context.Background(), userID, stateB, "code-b", sharedAS.URL())
			require.NoError(t, err)
			envB := kv.storedEnvelope(t, userID, cfgB.Name)
			require.NotNil(t, envB)
			require.Equal(t, clientIDB, envB.ClientID)
			require.Equal(t, "token-for-"+clientIDB, envB.Token.AccessToken)
		})
	}
}

func TestDynamicOAuthTrustReset(t *testing.T) {
	for _, tc := range []struct {
		name    string
		migrate bool
	}{
		{name: "new issuer", migrate: true},
		{name: "same issuer still requires a fresh client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const user = "alice"
			original := newDCRTestAuthServer(t)
			next := original
			if tc.migrate {
				next = newDCRTestAuthServer(t)
				next.prefix = "new"
			}
			var issuer atomic.Value
			issuer.Store(original.URL())
			resource := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(oauthex.ProtectedResourceMetadata{
					Resource:             "http://" + r.Host + "/mcp",
					AuthorizationServers: []string{issuer.Load().(string)},
				})
			}))
			defer resource.Close()
			cfg := ServerConfig{ID: "docs-id", Name: "Docs", BaseURL: resource.URL + "/mcp", Enabled: true}
			manager := NewOAuthManager(newStatefulKVClient(t).mockClient(t), "https://site.example.com/oauth/callback", resource.Client(), func(name string) (ServerConfig, bool) {
				return cfg, name == cfg.Name
			})
			start := func() url.Values {
				raw, err := manager.InitiateOAuthFlowForServer(ctx, user, cfg)
				require.NoError(t, err)
				u, err := url.Parse(raw)
				require.NoError(t, err)
				return u.Query()
			}
			first := start()
			_, err := manager.ProcessCallback(ctx, user, first.Get("state"), "code", original.URL())
			require.NoError(t, err)
			pending := start()
			if tc.migrate {
				issuer.Store(next.URL())
				_, err = manager.InitiateOAuthFlowForServer(ctx, user, cfg)
				require.Error(t, err)
				require.Zero(t, next.registerCalls())
			}
			// Simulate a peer seeing the config update before the sign-in sweep.
			cfg.OAuthTrustID = "reset-1"
			hasToken, err := manager.HasStoredToken(user, cfg)
			require.NoError(t, err)
			require.False(t, hasToken)
			_, err = manager.ProcessCallback(ctx, user, pending.Get("state"), "old-code", original.URL())
			require.Error(t, err)
			fresh := start()
			require.NotEqual(t, first.Get("client_id"), fresh.Get("client_id"))
			_, err = manager.ProcessCallback(ctx, user, fresh.Get("state"), "new-code", next.URL())
			require.NoError(t, err)
			require.Equal(t, fresh.Get("client_id"), start().Get("client_id"))
			grant, _, err := manager.loadGrantForServer(user, cfg)
			require.NoError(t, err)
			require.NotNil(t, grant)
			grant.Token.Expiry = time.Now().Add(-time.Minute)
			require.NoError(t, manager.storeTokenEnvelope(user, cfg.Name, grant))
			source, err := newUserOAuthHandler(user, cfg, manager).TokenSource(ctx)
			require.NoError(t, err)
			require.NotNil(t, source)
			token, err := source.Token()
			require.NoError(t, err)
			require.Equal(t, "token-for-"+fresh.Get("client_id"), token.AccessToken)
			if tc.migrate {
				issuer.Store(original.URL())
				_, err = manager.InitiateOAuthFlowForServer(ctx, user, cfg)
				require.Error(t, err, "new issuer must stay pinned")
			}
		})
	}
}

// TestLegacyClientCredentialsFallbackForExistingGrants verifies that token
// refresh and disconnect revocation fall back to legacy AS-only stored client
// credentials only when the stored entry's client ID matches the grant's.
func TestLegacyClientCredentialsFallbackForExistingGrants(t *testing.T) {
	const userID = "user-1"
	const serverName = "legacy-srv"
	const serverURL = "https://mcp-legacy.example.com/mcp"

	tests := []struct {
		name               string
		operation          string // "refresh" or "revoke"
		grantClientID      string
		seedScopedEntry    bool
		wantRefreshSuccess bool
		wantLegacyAuthSent bool
	}{
		{
			name:               "refresh uses legacy credentials when client ID matches grant",
			operation:          "refresh",
			grantClientID:      "legacy-client",
			wantRefreshSuccess: true,
			wantLegacyAuthSent: true,
		},
		{
			name:               "refresh uses legacy credentials when scoped entry holds a different client ID",
			operation:          "refresh",
			grantClientID:      "legacy-client",
			seedScopedEntry:    true,
			wantRefreshSuccess: true,
			wantLegacyAuthSent: true,
		},
		{
			name:               "refresh rejects legacy credentials when client ID does not match grant",
			operation:          "refresh",
			grantClientID:      "other-client",
			wantRefreshSuccess: false,
			wantLegacyAuthSent: false,
		},
		{
			name:               "revocation uses legacy credentials when client ID matches grant",
			operation:          "revoke",
			grantClientID:      "legacy-client",
			wantLegacyAuthSent: true,
		},
		{
			name:               "revocation uses legacy credentials when scoped entry holds a different client ID",
			operation:          "revoke",
			grantClientID:      "legacy-client",
			seedScopedEntry:    true,
			wantLegacyAuthSent: true,
		},
		{
			name:               "revocation ignores legacy credentials when client ID does not match grant",
			operation:          "revoke",
			grantClientID:      "other-client",
			wantLegacyAuthSent: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			as := newDCRTestAuthServer(t)
			as.addClient("legacy-client", "legacy-secret")
			as.addClient("scoped-client", "scoped-secret")

			kv := newStatefulKVClient(t)
			putLegacyClientCredentials(t, kv, as.URL(), &ClientCredentials{
				ClientID:                "legacy-client",
				ClientSecret:            "legacy-secret",
				ServerURL:               as.URL(),
				TokenEndpointAuthMethod: authMethodPost,
			})

			kv.putEnvelope(t, userID, serverName, &storedTokenEnvelope{
				Version: tokenEnvelopeVersion,
				Token: &oauth2.Token{
					AccessToken:  "expired-access",
					RefreshToken: "stored-refresh",
					TokenType:    "Bearer",
					Expiry:       time.Now().Add(-time.Hour),
				},
				Issuer:             as.URL(),
				TokenEndpoint:      as.URL() + "/token",
				AuthServerURL:      as.URL(),
				ClientID:           tt.grantClientID,
				AuthMethod:         authMethodPost,
				Resource:           serverURL,
				RevocationEndpoint: as.URL() + "/revoke",
				ServerOrigin:       canonicalOriginFromString(serverURL),
				ServerConfigID:     "srv-legacy-id",
			})

			serverCfg := ServerConfig{
				ID:      "srv-legacy-id",
				Name:    serverName,
				Enabled: true,
				BaseURL: serverURL,
			}
			httpClient := &http.Client{Timeout: 10 * time.Second}
			manager := NewOAuthManager(kv.mockClient(t), "https://site.example.com/plugins/mattermost-ai/oauth/callback", httpClient, func(name string) (ServerConfig, bool) {
				if name == serverName {
					return serverCfg, true
				}
				return ServerConfig{}, false
			})
			if tt.seedScopedEntry {
				require.NoError(t, manager.storeClientCredentials(serverURL, as.URL()+"/token", "", &ClientCredentials{
					ClientID:                "scoped-client",
					ClientSecret:            "scoped-secret",
					ServerURL:               as.URL(),
					TokenEndpointAuthMethod: authMethodPost,
				}))
			}

			switch tt.operation {
			case "refresh":
				ts, err := newUserOAuthHandler(userID, serverCfg, manager).TokenSource(context.Background())
				require.NoError(t, err)
				require.NotNil(t, ts)

				tok, err := ts.Token()
				if tt.wantRefreshSuccess {
					require.NoError(t, err)
					require.Equal(t, "token-for-legacy-client", tok.AccessToken)
					as.mu.Lock()
					gotID, gotSecret, hits := as.lastTokenClientID, as.lastTokenClientSecret, as.tokenHits
					as.mu.Unlock()
					require.Equal(t, 1, hits)
					require.Equal(t, "legacy-client", gotID)
					require.Equal(t, "legacy-secret", gotSecret)
				} else {
					require.Error(t, err)
					var unauthorized *mcpUnauthorized
					require.ErrorAs(t, err, &unauthorized)
					as.mu.Lock()
					hits := as.tokenHits
					as.mu.Unlock()
					require.Zero(t, hits)
				}

			case "revoke":
				require.NoError(t, manager.DeleteUserToken(context.Background(), userID, serverName))
				require.False(t, kv.exists(userID, serverName), "local grant must be deleted")

				as.mu.Lock()
				gotID, gotSecret, hits := as.lastRevokeClientID, as.lastRevokeSecret, as.revokeHits
				as.mu.Unlock()

				if tt.wantLegacyAuthSent {
					require.Equal(t, 1, hits)
					require.Equal(t, "legacy-client", gotID)
					require.Equal(t, "legacy-secret", gotSecret)
				} else {
					require.NotEqual(t, "legacy-client", gotID, "mismatched legacy client ID must not be sent")
					require.Empty(t, gotSecret, "mismatched legacy client secret must not be sent")
				}
			}
		})
	}
}

func TestFallbackDiscoveryIssuerPinning(t *testing.T) {
	const (
		userID     = "user123"
		serverName = "fallback-pin-server"
		serverPath = "/mcp"
	)

	tests := []struct {
		name               string
		staticClientID     string
		staticSecret       string
		fallbackBranch     string // "full" (PRM + AS fail) or "as-only" (PRM succeeds, AS fails)
		prePinMode         string // "", "authoritative", or "legacy-issuer-only"
		completeCallback   bool
		concurrentPinOnCB  bool
		wantFirstErr       bool
		wantRecoveryErr    bool
		wantPostSwapErr    bool
		wantCallbackErr    bool
		wantFallbackTokens int
	}{
		{
			name:           "DCR full discovery failure does not pin and recovers with external AS",
			fallbackBranch: "full",
			wantFirstErr:   true,
		},
		{
			name:           "DCR AS metadata failure does not pin and recovers with multi-origin AS",
			fallbackBranch: "as-only",
			wantFirstErr:   true,
		},
		{
			name:           "static credentials full discovery failure does not pin before callback and recovers with external AS",
			staticClientID: "static-client",
			staticSecret:   "static-secret",
			fallbackBranch: "full",
		},
		{
			name:           "static credentials AS metadata failure does not pin before callback and recovers with multi-origin AS",
			staticClientID: "static-client",
			staticSecret:   "static-secret",
			fallbackBranch: "as-only",
		},
		{
			name:            "already-pinned server still rejects fallback discovery with mismatched issuer",
			staticClientID:  "static-client",
			staticSecret:    "static-secret",
			fallbackBranch:  "full",
			prePinMode:      "authoritative",
			wantFirstErr:    true,
			wantRecoveryErr: false,
		},
		{
			name:           "legacy issuer-only pin is not backfilled by AS metadata fallback and recovers with multi-origin AS",
			staticClientID: "static-client",
			staticSecret:   "static-secret",
			fallbackBranch: "as-only",
			prePinMode:     "legacy-issuer-only",
		},
		{
			name:               "static credentials fallback pins after successful callback and rejects later issuer swap",
			staticClientID:     "static-client",
			staticSecret:       "static-secret",
			fallbackBranch:     "full",
			completeCallback:   true,
			wantPostSwapErr:    true,
			wantFallbackTokens: 1,
		},
		{
			name:               "static credentials fallback callback fails closed before token exchange when conflicting pin appeared concurrently",
			staticClientID:     "static-client",
			staticSecret:       "static-secret",
			fallbackBranch:     "full",
			completeCallback:   true,
			concurrentPinOnCB:  true,
			wantCallbackErr:    true,
			wantFallbackTokens: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			as1 := newDCRTestAuthServer(t)
			as2 := newDCRTestAuthServer(t)

			var mu sync.Mutex
			discoveryAvailable := false
			fallbackTokenHits := 0
			var mcpURL string

			mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				available := discoveryAvailable
				mu.Unlock()

				switch r.URL.Path {
				case "/.well-known/oauth-protected-resource" + serverPath, "/.well-known/oauth-protected-resource":
					if !available && tt.fallbackBranch == "full" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					authServer := as1.URL()
					if tt.fallbackBranch == "as-only" {
						authServer = mcpURL
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(oauthex.ProtectedResourceMetadata{
						Resource:             mcpURL + serverPath,
						AuthorizationServers: []string{authServer},
					})
				case "/.well-known/oauth-authorization-server", "/.well-known/openid-configuration":
					if !available {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(oauthex.AuthServerMeta{
						Issuer:                        mcpURL,
						AuthorizationEndpoint:         as1.URL() + "/authorize",
						TokenEndpoint:                 as1.URL() + "/token",
						RegistrationEndpoint:          as1.URL() + "/register",
						RevocationEndpoint:            as1.URL() + "/revoke",
						CodeChallengeMethodsSupported: []string{"S256"},
					})
				case "/token":
					mu.Lock()
					fallbackTokenHits++
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token": "fallback-access-token",
						"token_type":   "Bearer",
						"expires_in":   3600,
					})
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(mcpSrv.Close)
			mcpURL = mcpSrv.URL

			serverCfg := ServerConfig{
				ID:           "srv-fallback-id",
				Name:         serverName,
				Enabled:      true,
				BaseURL:      mcpURL + serverPath,
				ClientID:     tt.staticClientID,
				ClientSecret: tt.staticSecret,
			}

			kv := newStatefulKVClient(t)
			sum := sha256.Sum256([]byte(serverName + "|" + tt.staticClientID + "|" + serverCfg.BaseURL))
			pinKey := "mcp_oauth_issuer_pin_v1_" + hex.EncodeToString(sum[:16])

			switch tt.prePinMode {
			case "authoritative":
				pinBytes, marshalErr := json.Marshal(&staticIssuerPin{
					Issuer:                      as1.URL(),
					AuthorizationEndpointOrigin: canonicalOriginFromString(as1.URL()),
					TokenEndpointOrigin:         canonicalOriginFromString(as1.URL()),
					RegistrationEndpointOrigin:  canonicalOriginFromString(as1.URL()),
					RevocationEndpointOrigin:    canonicalOriginFromString(as1.URL()),
				})
				require.NoError(t, marshalErr)
				kv.data[pinKey] = pinBytes
			case "legacy-issuer-only":
				kv.data[pinKey] = []byte(fmt.Sprintf(`{"issuer":%q}`, mcpURL))
			}

			httpClient := &http.Client{Timeout: 10 * time.Second}
			manager := NewOAuthManager(kv.mockClient(t), "https://site.example.com/plugins/mattermost-ai/oauth/callback", httpClient, func(name string) (ServerConfig, bool) {
				if name == serverName {
					return serverCfg, true
				}
				return ServerConfig{}, false
			})

			// Step 1: First initiation while discovery is failing (fallback branch).
			authURL1, err := manager.InitiateOAuthFlowForServer(context.Background(), userID, serverCfg)
			if tt.wantFirstErr {
				require.Error(t, err)
				require.Empty(t, authURL1)
			} else {
				require.NoError(t, err)
				require.NotEmpty(t, authURL1)
			}

			// Fallback initiation must never create a new pin or backfill a legacy pin.
			if tt.prePinMode == "" {
				_, exists := kv.data[pinKey]
				require.False(t, exists, "fallback initiation must not persist an issuer pin")
			}
			if tt.prePinMode == "legacy-issuer-only" {
				var pin staticIssuerPin
				require.NoError(t, json.Unmarshal(kv.data[pinKey], &pin))
				require.False(t, pin.hasEndpointOrigins(), "fallback initiation must not backfill legacy issuer-only pin")
			}

			if tt.completeCallback {
				parsed, parseErr := url.Parse(authURL1)
				require.NoError(t, parseErr)
				state := parsed.Query().Get("state")
				require.NotEmpty(t, state)

				if tt.concurrentPinOnCB {
					pinBytes, marshalErr := json.Marshal(&staticIssuerPin{
						Issuer:                      as2.URL(),
						AuthorizationEndpointOrigin: canonicalOriginFromString(as2.URL()),
						TokenEndpointOrigin:         canonicalOriginFromString(as2.URL()),
					})
					require.NoError(t, marshalErr)
					kv.data[pinKey] = pinBytes
				}

				_, cbErr := manager.ProcessCallback(context.Background(), userID, state, "code-123", "")
				if tt.wantCallbackErr {
					require.Error(t, cbErr)
				} else {
					require.NoError(t, cbErr)
					_, exists := kv.data[pinKey]
					require.True(t, exists, "successful fallback callback must persist the issuer pin")
				}

				mu.Lock()
				gotHits := fallbackTokenHits
				mu.Unlock()
				require.Equal(t, tt.wantFallbackTokens, gotHits)

				if tt.wantPostSwapErr {
					mu.Lock()
					discoveryAvailable = true
					mu.Unlock()
					_, swapErr := manager.InitiateOAuthFlowForServer(context.Background(), userID, serverCfg)
					require.Error(t, swapErr, "subsequent issuer swap after fallback pin must be rejected")
				}
				return
			}

			// Step 2: Discovery recovers; authoritative metadata must succeed and persist the pin.
			mu.Lock()
			discoveryAvailable = true
			mu.Unlock()

			authURL2, err := manager.InitiateOAuthFlowForServer(context.Background(), userID, serverCfg)
			if tt.wantRecoveryErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NotEmpty(t, authURL2)
			parsed2, parseErr := url.Parse(authURL2)
			require.NoError(t, parseErr)
			require.Equal(t, canonicalOriginFromString(as1.URL()), canonicalOrigin(parsed2))

			var persisted staticIssuerPin
			require.NoError(t, json.Unmarshal(kv.data[pinKey], &persisted))
			require.Equal(t, canonicalOriginFromString(as1.URL()), persisted.TokenEndpointOrigin)
		})
	}
}

func TestClientCredentialsScopedByTokenEndpointOrigin(t *testing.T) {
	const userID = "user123"

	tests := []struct {
		name               string
		secondServerName   string
		secondPath         string
		secondTokenAS      string // "as1" or "as2"
		secondAdvertiseDCR bool
		wantSecondErr      bool
		wantAS1RegCalls    int
		wantAS2RegCalls    int
	}{
		{
			name:               "same origin different paths with different token endpoint origins do not share credentials",
			secondServerName:   "srv-b",
			secondPath:         "/b",
			secondTokenAS:      "as2",
			secondAdvertiseDCR: true,
			wantAS1RegCalls:    1,
			wantAS2RegCalls:    1,
		},
		{
			name:               "same origin different paths with different token endpoint origin and no DCR fails closed",
			secondServerName:   "srv-b",
			secondPath:         "/b",
			secondTokenAS:      "as2",
			secondAdvertiseDCR: false,
			wantSecondErr:      true,
			wantAS1RegCalls:    1,
			wantAS2RegCalls:    0,
		},
		{
			name:               "same origin different paths with matching token endpoint origin reuse credentials",
			secondServerName:   "srv-b",
			secondPath:         "/b",
			secondTokenAS:      "as1",
			secondAdvertiseDCR: true,
			wantAS1RegCalls:    1,
			wantAS2RegCalls:    0,
		},
		{
			name:               "re-pinned server on same origin with new token endpoint origin registers separate credentials",
			secondServerName:   "srv-a-repinned",
			secondPath:         "/a",
			secondTokenAS:      "as2",
			secondAdvertiseDCR: true,
			wantAS1RegCalls:    1,
			wantAS2RegCalls:    1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			as1 := newDCRTestAuthServer(t)
			as2 := newDCRTestAuthServer(t)
			as2.prefix = "as2"

			var mu sync.Mutex
			activeTokenAS := as1
			activeAdvertiseDCR := true
			var mcpURL string

			mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				tokenAS := activeTokenAS
				advertiseDCR := activeAdvertiseDCR
				mu.Unlock()

				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server", "/.well-known/openid-configuration":
					regEndpoint := ""
					if advertiseDCR {
						regEndpoint = tokenAS.URL() + "/register"
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(oauthex.AuthServerMeta{
						Issuer:                        mcpURL,
						AuthorizationEndpoint:         tokenAS.URL() + "/authorize",
						TokenEndpoint:                 tokenAS.URL() + "/token",
						RegistrationEndpoint:          regEndpoint,
						CodeChallengeMethodsSupported: []string{"S256"},
					})
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(mcpSrv.Close)
			mcpURL = mcpSrv.URL

			cfg1 := ServerConfig{
				ID:      "srv-id-a",
				Name:    "srv-a",
				Enabled: true,
				BaseURL: mcpURL + "/a",
			}
			cfg2 := ServerConfig{
				ID:      "srv-id-b",
				Name:    tt.secondServerName,
				Enabled: true,
				BaseURL: mcpURL + tt.secondPath,
			}

			kv := newStatefulKVClient(t)
			httpClient := &http.Client{Timeout: 10 * time.Second}
			manager := NewOAuthManager(kv.mockClient(t), "https://site.example.com/plugins/mattermost-ai/oauth/callback", httpClient, func(name string) (ServerConfig, bool) {
				switch name {
				case cfg1.Name:
					return cfg1, true
				case cfg2.Name:
					return cfg2, true
				default:
					return ServerConfig{}, false
				}
			})

			// Flow 1 registers credentials with as1 under issuer mcpURL.
			authURL1, err := manager.InitiateOAuthFlowForServer(context.Background(), userID, cfg1)
			require.NoError(t, err)
			parsed1, err := url.Parse(authURL1)
			require.NoError(t, err)
			client1ID := parsed1.Query().Get("client_id")
			require.NotEmpty(t, client1ID)

			as1.mu.Lock()
			as1Secret := as1.clients[client1ID]
			as1.mu.Unlock()
			require.NotEmpty(t, as1Secret)

			// Switch metadata for Flow 2.
			mu.Lock()
			if tt.secondTokenAS == "as2" {
				activeTokenAS = as2
			}
			activeAdvertiseDCR = tt.secondAdvertiseDCR
			mu.Unlock()

			authURL2, err := manager.InitiateOAuthFlowForServer(context.Background(), userID, cfg2)
			if tt.wantSecondErr {
				require.Error(t, err)
				require.Empty(t, authURL2)
				require.Equal(t, tt.wantAS1RegCalls, as1.registerCalls())
				require.Equal(t, tt.wantAS2RegCalls, as2.registerCalls())
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantAS1RegCalls, as1.registerCalls())
			require.Equal(t, tt.wantAS2RegCalls, as2.registerCalls())

			parsed2, err := url.Parse(authURL2)
			require.NoError(t, err)
			state2 := parsed2.Query().Get("state")
			require.NotEmpty(t, state2)

			_, err = manager.ProcessCallback(context.Background(), userID, state2, "code-2", "")
			require.NoError(t, err)

			if tt.secondTokenAS == "as2" {
				as2.mu.Lock()
				gotID := as2.lastTokenClientID
				gotSecret := as2.lastTokenClientSecret
				gotHits := as2.tokenHits
				as2.mu.Unlock()
				require.Equal(t, 1, gotHits)
				require.NotEqual(t, client1ID, gotID, "as1 client ID must never be sent to as2 token endpoint")
				require.NotEqual(t, as1Secret, gotSecret, "as1 client secret must never be sent to as2 token endpoint")
				require.Equal(t, "as2-client-1", gotID)
				require.Equal(t, "as2-secret-1", gotSecret)
			} else {
				require.Equal(t, client1ID, parsed2.Query().Get("client_id"), "matching token endpoint origin should reuse credentials")
			}
		})
	}
}
