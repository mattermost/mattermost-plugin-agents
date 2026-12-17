// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

const (
	// oauthClientName is the human-readable RFC 7591 client_name shown on
	// authorization server consent screens. "Mattermost Agents" is a brand
	// name and is deliberately not translated.
	oauthClientName         = "Mattermost Agents"
	oauthCallbackPathSuffix = "/oauth/callback"
)

type OAuthNeededError struct {
	authURL     string
	metadataURL string
}

func (e *OAuthNeededError) Error() string {
	if e.authURL == "" {
		return "OAuth flow needed"
	}
	return fmt.Sprintf("OAuth flow needed, please visit: %s", e.authURL)
}
func (e *OAuthNeededError) AuthURL() string {
	return e.authURL
}

// MetadataURL returns the RFC 9728 resource_metadata URL from the upstream
// 401 challenge when known (may be empty).
func (e *OAuthNeededError) MetadataURL() string {
	return e.metadataURL
}

func (e *OAuthNeededError) Unwrap() error {
	return nil
}

// generateState generates a random state parameter for OAuth
func generateState() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// ServerConfigLookup resolves a server's current configuration by its ID.
// It returns the config and true if found, or a zero value and false if not.
type ServerConfigLookup func(serverID string) (ServerConfig, bool)

type OAuthManager struct {
	pluginAPI          mmapi.Client
	callbackURL        string
	httpClient         *http.Client
	serverConfigLookup ServerConfigLookup
}

func NewOAuthManager(pluginAPI mmapi.Client, callbackURL string, httpClient *http.Client, serverConfigLookup ServerConfigLookup) *OAuthManager {
	return &OAuthManager{
		pluginAPI:          pluginAPI,
		callbackURL:        callbackURL,
		httpClient:         httpClient,
		serverConfigLookup: serverConfigLookup,
	}
}

func (m *OAuthManager) StartURL(serverID string) string {
	baseURL := strings.TrimSuffix(m.callbackURL, oauthCallbackPathSuffix)
	baseURL = strings.TrimRight(baseURL, "/")
	if baseURL == "" {
		return ""
	}

	return fmt.Sprintf("%s/mcp/oauth/%s/start", baseURL, url.PathEscape(serverID))
}

// StaticOAuthCredentials holds pre-configured OAuth client credentials from server config.
// When set, these bypass Dynamic Client Registration (RFC 7591) for providers that
// require a pre-registered OAuth application.
type StaticOAuthCredentials struct {
	ClientID     string
	ClientSecret string
}

// loadOrCreateClientCredentials gets existing client credentials or creates new ones using dynamic client registration.
// If staticCreds is non-nil and has a ClientID, those credentials are used directly (skipping DCR).
func (m *OAuthManager) loadOrCreateClientCredentials(ctx context.Context, mcpServerOrigin, serverURL, tokenEndpoint string, staticCreds *StaticOAuthCredentials, registrationEndpoint string, supportedAuthMethods []string) (*ClientCredentials, error) {
	if staticCreds != nil && staticCreds.ClientID != "" {
		return &ClientCredentials{
			ClientID:     staticCreds.ClientID,
			ClientSecret: staticCreds.ClientSecret,
			ServerURL:    serverURL,
		}, nil
	}

	// Try to load existing credentials scoped to this MCP server origin, authorization server, and token endpoint origin.
	creds, err := m.loadClientCredentials(mcpServerOrigin, serverURL, tokenEndpoint)
	if err != nil {
		return nil, fmt.Errorf("failed to load client credentials: %w", err)
	}
	if creds != nil {
		// Loaded existing credentials
		return creds, nil
	}

	if registrationEndpoint == "" {
		// The selected authorization server's own metadata advertised no
		// registration endpoint. We deliberately do NOT fall back to
		// stripping the issuer's path and rediscovering at the root: that
		// could register the client against a different (root) authorization
		// server and then hand those credentials to this path-scoped one.
		// Fail closed instead.
		return nil, fmt.Errorf("authorization server %s does not advertise a dynamic client registration endpoint", serverURL)
	}

	// Register a new client via Dynamic Client Registration (RFC 7591). The
	// body-limited client caps the response size the SDK would otherwise read
	// unbounded, guarding against a hostile registration endpoint.
	// application_type is required by the MCP 2026-07-28 spec and inferred
	// from the callback URI (loopback => native, otherwise web), matching the
	// SDK's higher-level handler; strict OIDC servers reject a mismatch.
	//
	// The token endpoint auth method is chosen from what the server's
	// metadata advertises: registering with a method the server does not
	// support is rejected with invalid_client_metadata (e.g. Mattermost
	// servers advertise only "none" and "client_secret_post", not the RFC
	// 7591 default "client_secret_basic").
	authMethod := selectTokenEndpointAuthMethod(supportedAuthMethods)
	response, err := oauthex.RegisterClient(ctx, registrationEndpoint, &oauthex.ClientRegistrationMetadata{
		RedirectURIs:            []string{m.callbackURL},
		TokenEndpointAuthMethod: authMethod,
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		ClientName:              oauthClientName,
		ApplicationType:         inferApplicationType(m.callbackURL),
	}, noRedirectClient(m.bodyLimitedHTTPClient()))
	if err != nil {
		return nil, fmt.Errorf("failed to register OAuth client with server %s (registration endpoint: %s): %w", serverURL, registrationEndpoint, err)
	}

	// Create new credentials from registration response, preserving the
	// authentication method (public clients register with
	// token_endpoint_auth_method "none" and no secret) and secret expiry.
	// Fall back to the method we requested when the server does not echo one,
	// so refresh uses the right method instead of having to auto-detect.
	grantedAuthMethod := response.TokenEndpointAuthMethod
	if grantedAuthMethod == "" {
		grantedAuthMethod = authMethod
	}
	newCreds := &ClientCredentials{
		ClientID:                response.ClientID,
		ClientSecret:            response.ClientSecret,
		ServerURL:               serverURL,
		MCPServerOrigin:         normalizeServerOrigin(mcpServerOrigin),
		TokenEndpointOrigin:     normalizeServerOrigin(tokenEndpoint),
		CreatedAt:               time.Now(),
		TokenEndpointAuthMethod: grantedAuthMethod,
	}
	if !response.ClientSecretExpiresAt.IsZero() {
		newCreds.SecretExpiresAt = response.ClientSecretExpiresAt.Unix()
	}

	// Store the new credentials
	if err := m.storeClientCredentials(mcpServerOrigin, tokenEndpoint, newCreds); err != nil {
		return nil, fmt.Errorf("failed to store client credentials: %w", err)
	}

	m.pluginAPI.LogDebug("Successfully registered and stored new client credentials", "serverURL", serverURL, "clientID", response.ClientID)
	return newCreds, nil
}

// resolvedOAuthConfig carries the oauth2 configuration together with the
// discovery outcome it was derived from, so flows can bind sessions to the
// issuer/endpoints that were actually selected (see OAuthSession) and send
// the canonical RFC 8707 resource with authorization requests.
type resolvedOAuthConfig struct {
	config *oauth2.Config
	// issuer is the authorization server's issuer identifier from its
	// metadata (falls back to the URL discovery derived it from), used for
	// RFC 9207 iss verification.
	issuer string
	// requireIss reports whether the AS metadata advertised RFC 9207 support
	// (authorization_response_iss_parameter_supported), in which case the
	// callback must carry a matching iss parameter.
	requireIss bool
	// authServerURL is the URL client credentials are registered under.
	authServerURL string
	// resource is the canonical RFC 8707 resource identifier of the MCP
	// server (the PRM resource value when discovery produced one).
	resource string
	// revocationEndpoint is the AS's RFC 7009 revocation endpoint, when
	// advertised, so disconnecting can invalidate the grant at the provider.
	revocationEndpoint string
	// creds are the client credentials the config was assembled from.
	creds *ClientCredentials
	// extraAuthOpts are validated admin-configured authorization query parameters.
	extraAuthOpts []oauth2.AuthCodeOption
	// authoritativeDiscovery reports whether authorization server metadata was
	// fetched rather than falling back to conventional endpoints.
	authoritativeDiscovery bool
}

func (m *OAuthManager) resolveOAuthConfig(ctx context.Context, serverID, serverURL, metadataURL string, staticCreds *StaticOAuthCredentials, authorizationParams map[string]string) (*resolvedOAuthConfig, error) {
	parsedURL, err := url.Parse(serverURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse server URL: %w", err)
	}
	baseURL := fmt.Sprintf("%s://%s", parsedURL.Scheme, parsedURL.Host)

	// Try to discover OAuth endpoints using RFC 8414/9728
	authURL := baseURL + "/authorize" // Fallback
	tokenURL := baseURL + "/token"    // Fallback
	authServerURL := baseURL          // Fallback - per MCP spec, auth server is at base URL (path stripped)
	issuer := ""
	requireIss := false
	resource := serverURL // Fallback: canonical resource is the MCP server URL
	registrationEndpoint := ""
	revocationEndpoint := ""
	authoritativeDiscovery := false
	var scopes []string
	// authMethodsSupported carries the server's advertised
	// token_endpoint_auth_methods_supported so dynamic client registration
	// requests a method the server actually accepts.
	var authMethodsSupported []string

	// Attempt discovery (best effort, fall back to hardcoded endpoints if it fails).
	// Pass serverURL (not baseURL) so the well-known URL preserves any path component
	// per RFC 9728 Section 3.1 (e.g. /base/path -> /.well-known/oauth-protected-resource/base/path).
	if protectedMetadata, discErr := m.fetchProtectedResourceMetadata(ctx, serverURL, metadataURL); discErr == nil {
		scopes = protectedMetadata.ScopesSupported
		resource = protectedMetadata.Resource
		// Use first authorization server (fetchProtectedResourceMetadata
		// guarantees at least one).
		authServerIssuer := protectedMetadata.AuthorizationServers[0]
		if authMetadata, authErr := m.fetchAuthorizationServerMetadata(ctx, authServerIssuer); authErr == nil {
			authoritativeDiscovery = true
			authURL = authMetadata.AuthorizationEndpoint
			tokenURL = authMetadata.TokenEndpoint
			// Per OAuth best practices, credentials are registered with the authorization server
			authServerURL = authServerIssuer
			issuer = authMetadata.Issuer
			if authMetadata.Issuer != "" && strings.TrimSuffix(authMetadata.Issuer, "/") != strings.TrimSuffix(authServerURL, "/") {
				authServerURL = authMetadata.Issuer
			}
			requireIss = authMetadata.AuthorizationResponseIssParameterSupported
			registrationEndpoint = authMetadata.RegistrationEndpoint
			revocationEndpoint = authMetadata.RevocationEndpoint
			authMethodsSupported = authMetadata.TokenEndpointAuthMethodsSupported
			// Fall back to the AS metadata's advertised scopes when the
			// resource metadata did not carry any (some servers, e.g.
			// Mattermost, advertise scopes only here).
			if len(scopes) == 0 {
				scopes = authMetadata.ScopesSupported
			}
		} else {
			// Discovery explicitly named an authorization server but its
			// metadata is unavailable: fall back to conventional endpoints on
			// that issuer rather than on the resource server, and register
			// credentials against the right host.
			authURL = strings.TrimSuffix(authServerIssuer, "/") + "/authorize"
			tokenURL = strings.TrimSuffix(authServerIssuer, "/") + "/token"
			authServerURL = authServerIssuer
			issuer = authServerIssuer
			m.pluginAPI.LogWarn("MCP OAuth discovery: authorization server metadata unavailable; using conventional endpoints on the discovered issuer — if authorization fails with 404, the server's OAuth metadata is likely misconfigured",
				"serverURL", serverURL,
				"authServerIssuer", authServerIssuer,
				"authorizationEndpoint", authURL,
				"error", authErr)
		}
	} else {
		// If protected resource metadata fails, assume the resource server is the authorization server
		// and try the authorization server metadata endpoint directly (existing MCP server behavior).
		// Use baseURL (path stripped) per MCP spec: the authorization base URL is derived by
		// discarding the path component from the MCP server URL.
		authMetadata, authErr := m.fetchAuthorizationServerMetadata(ctx, baseURL)
		if authErr == nil {
			authoritativeDiscovery = true
			authURL = authMetadata.AuthorizationEndpoint
			tokenURL = authMetadata.TokenEndpoint
			issuer = authMetadata.Issuer
			if authMetadata.Issuer != "" && strings.TrimSuffix(authMetadata.Issuer, "/") != strings.TrimSuffix(authServerURL, "/") {
				authServerURL = authMetadata.Issuer
			}
			requireIss = authMetadata.AuthorizationResponseIssParameterSupported
			registrationEndpoint = authMetadata.RegistrationEndpoint
			revocationEndpoint = authMetadata.RevocationEndpoint
			authMethodsSupported = authMetadata.TokenEndpointAuthMethodsSupported
			scopes = authMetadata.ScopesSupported
		} else {
			// Complete discovery failure: the conventional /authorize and
			// /token endpoints on the server's base URL are a last resort
			// for pre-discovery-era servers and usually 404 on modern ones.
			// Be loud about it: this is the most common cause of a broken
			// authorization redirect.
			m.pluginAPI.LogWarn("MCP OAuth discovery failed entirely; falling back to conventional endpoints on the MCP server base URL — if authorization fails with 404, check the server's protected-resource and authorization-server metadata",
				"serverURL", serverURL,
				"authorizationEndpoint", authURL,
				"protectedResourceMetadataError", discErr,
				"authorizationServerMetadataError", authErr)
		}
	}
	if issuer == "" {
		issuer = authServerURL
	}

	// Validate authorization parameters before storing an issuer pin or registering a client.
	extraAuthOpts, err := authorizationParamOptions(authURL, authorizationParams)
	if err != nil {
		return nil, err
	}

	// Verify the resolved authorization server endpoints against the callback origin policy
	// and issuer pin before loading or registering client credentials.
	if err = m.checkIssuerOriginPolicy(serverURL, staticCreds, issuer, authServerURL, authURL, tokenURL, registrationEndpoint, revocationEndpoint); err != nil {
		return nil, err
	}
	if err = m.checkIssuerPin(serverID, serverURL, staticCredsClientID(staticCreds), issuer, authURL, tokenURL, registrationEndpoint, revocationEndpoint, authoritativeDiscovery); err != nil {
		return nil, err
	}

	// Get client credentials for the authorization server (not the protected resource)
	// Per OAuth 2.0 best practices, client credentials are registered with and belong to
	// the authorization server, not the protected resource.
	// If static credentials are provided, they are used directly (skipping DCR).
	clientCreds, err := m.loadOrCreateClientCredentials(ctx, serverURL, authServerURL, tokenURL, staticCreds, registrationEndpoint, authMethodsSupported)
	if err != nil {
		return nil, fmt.Errorf("failed to get client credentials: %w", err)
	}

	return &resolvedOAuthConfig{
		config:                 m.oauthConfigFromCredentials(clientCreds, authURL, tokenURL, scopes),
		issuer:                 issuer,
		requireIss:             requireIss,
		authServerURL:          authServerURL,
		resource:               resource,
		revocationEndpoint:     revocationEndpoint,
		creds:                  clientCreds,
		extraAuthOpts:          extraAuthOpts,
		authoritativeDiscovery: authoritativeDiscovery,
	}, nil
}

// oauthConfigFromCredentials assembles the oauth2.Config for a set of client
// credentials. Public clients (empty secret) authenticate by sending only
// client_id in the request body.
func (m *OAuthManager) oauthConfigFromCredentials(clientCreds *ClientCredentials, authURL, tokenURL string, scopes []string) *oauth2.Config {
	endpoint := oauth2.Endpoint{
		AuthURL:  authURL,
		TokenURL: tokenURL,
	}
	if clientCreds.ClientSecret == "" {
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	}
	return &oauth2.Config{
		ClientID:     clientCreds.ClientID,
		ClientSecret: clientCreds.ClientSecret,
		RedirectURL:  m.callbackURL,
		Scopes:       scopes,
		Endpoint:     endpoint,
	}
}

func (m *OAuthManager) InitiateOAuthFlowForServer(ctx context.Context, userID string, serverConfig ServerConfig) (string, error) {
	return m.InitiateOAuthFlowForServerWithMetadata(ctx, userID, serverConfig, "", "")
}

// InitiateOAuthFlowForServerWithMetadata starts OAuth like InitiateOAuthFlowForServer but passes
// resource_metadata from the upstream 401 when present (RFC 9728) and the
// space-separated scope from an insufficient_scope challenge when present
// (treated as authoritative per the MCP specification).
func (m *OAuthManager) InitiateOAuthFlowForServerWithMetadata(ctx context.Context, userID string, serverConfig ServerConfig, metadataURL, challengeScope string) (string, error) {
	return m.initiateOAuthFlow(ctx, userID, serverConfig.ID, serverConfig.Name, serverConfig.BaseURL, metadataURL, challengeScope, staticOAuthCreds(serverConfig), serverConfig.AuthorizationParams)
}

// InitiateOAuthFlow starts a sign-in for a server known only by name and URL;
// its grant is bound to the server's configuration ID at callback time.
func (m *OAuthManager) InitiateOAuthFlow(ctx context.Context, userID, serverID, serverURL, metadataURL, challengeScope string, staticCreds *StaticOAuthCredentials) (string, error) {
	return m.initiateOAuthFlow(ctx, userID, "", serverID, serverURL, metadataURL, challengeScope, staticCreds, nil)
}

func (m *OAuthManager) initiateOAuthFlow(ctx context.Context, userID, serverConfigID, serverID, serverURL, metadataURL, challengeScope string, staticCreds *StaticOAuthCredentials, authorizationParams map[string]string) (string, error) {
	// Generate PKCE parameters
	codeVerifier := oauth2.GenerateVerifier()

	// Generate state parameter
	state, err := generateState()
	if err != nil {
		return "", fmt.Errorf("failed to generate state: %w", err)
	}

	// Get OAuth config together with the discovery outcome it is based on.
	resolved, err := m.resolveOAuthConfig(ctx, serverID, serverURL, metadataURL, staticCreds, authorizationParams)
	if err != nil {
		return "", fmt.Errorf("failed to create OAuth config: %w", err)
	}

	// Scopes from a WWW-Authenticate challenge are authoritative per the MCP
	// specification: they override the metadata-advertised default.
	if challengeScope != "" {
		resolved.config.Scopes = strings.Fields(challengeScope)
	}

	// Build authorization URL with PKCE and the canonical RFC 8707 resource
	// so the authorization server audience-restricts the issued token to this
	// MCP server. Protocol options come last so they always win over
	// admin-configured parameters as defense in depth.
	authOpts := []oauth2.AuthCodeOption{
		oauth2.S256ChallengeOption(codeVerifier),
		oauth2.SetAuthURLParam("resource", resolved.resource),
	}
	authURL := resolved.config.AuthCodeURL(state, append(resolved.extraAuthOpts, authOpts...)...)

	// Store OAuth session, bound to the discovery outcome so the callback
	// exchanges the code against exactly these endpoints (see OAuthSession).
	// Only the StaticClientID is persisted so ProcessCallback knows whether
	// to look up static credentials; the secret itself is re-derived from the
	// live plugin config via serverConfigLookup at callback time.
	if err := m.storeSession(&OAuthSession{
		UserID:             userID,
		ServerID:           serverID,
		ServerURL:          serverURL,
		ServerConfigID:     serverConfigID,
		ServerMetadataURL:  metadataURL,
		CodeVerifier:       codeVerifier,
		State:              state,
		StaticClientID:     staticCredsClientID(staticCreds),
		CreatedAt:          time.Now(),
		Issuer:             resolved.issuer,
		RequireIss:         resolved.requireIss,
		AuthServerURL:      resolved.authServerURL,
		TokenEndpoint:      resolved.config.Endpoint.TokenURL,
		ResourceURL:        resolved.resource,
		Scopes:             resolved.config.Scopes,
		ClientID:           resolved.creds.ClientID,
		AuthMethod:         resolved.creds.TokenEndpointAuthMethod,
		RevocationEndpoint: resolved.revocationEndpoint,
		FallbackDiscovery:  !resolved.authoritativeDiscovery,
	}); err != nil {
		return "", fmt.Errorf("failed to store OAuth session: %w", err)
	}

	return authURL, nil
}

// staticIssuerPin records the authorization server issuer and endpoint origins
// first observed for an MCP server's OAuth configuration.
type staticIssuerPin struct {
	Issuer                      string `json:"issuer"`
	AuthorizationEndpointOrigin string `json:"authorizationEndpointOrigin,omitempty"`
	TokenEndpointOrigin         string `json:"tokenEndpointOrigin,omitempty"`
	RegistrationEndpointOrigin  string `json:"registrationEndpointOrigin,omitempty"`
	RevocationEndpointOrigin    string `json:"revocationEndpointOrigin,omitempty"`
}

func (p staticIssuerPin) hasEndpointOrigins() bool {
	return p.AuthorizationEndpointOrigin != "" ||
		p.TokenEndpointOrigin != "" ||
		p.RegistrationEndpointOrigin != "" ||
		p.RevocationEndpointOrigin != ""
}

func (p staticIssuerPin) hasPinnedOrigin(origin string) bool {
	if origin == "" {
		return false
	}
	return origin == canonicalOriginFromString(p.Issuer) ||
		origin == p.AuthorizationEndpointOrigin ||
		origin == p.TokenEndpointOrigin ||
		origin == p.RegistrationEndpointOrigin ||
		origin == p.RevocationEndpointOrigin
}

func verifyIssuerPin(pin, desired staticIssuerPin) error {
	if pin.Issuer != desired.Issuer {
		return fmt.Errorf("authorization server issuer %q does not match the issuer %q this server was first used with; if this change is intentional, update the MCP server configuration (name, base URL, or client ID) to re-pin", desired.Issuer, pin.Issuer)
	}
	if !pin.hasEndpointOrigins() {
		return nil
	}
	checkEndpoint := func(name, pinned, current string) error {
		if current == "" {
			return nil
		}
		if pinned != "" {
			if pinned != current {
				return fmt.Errorf("authorization server %s origin %q does not match the pinned origin %q this server was first used with; if this change is intentional, update the MCP server configuration (name, base URL, or client ID) to re-pin", name, current, pinned)
			}
			return nil
		}
		if !pin.hasPinnedOrigin(current) {
			return fmt.Errorf("authorization server %s origin %q does not match any pinned origin this server was first used with; if this change is intentional, update the MCP server configuration (name, base URL, or client ID) to re-pin", name, current)
		}
		return nil
	}
	if err := checkEndpoint("authorization endpoint", pin.AuthorizationEndpointOrigin, desired.AuthorizationEndpointOrigin); err != nil {
		return err
	}
	if err := checkEndpoint("token endpoint", pin.TokenEndpointOrigin, desired.TokenEndpointOrigin); err != nil {
		return err
	}
	if err := checkEndpoint("registration endpoint", pin.RegistrationEndpointOrigin, desired.RegistrationEndpointOrigin); err != nil {
		return err
	}
	if err := checkEndpoint("revocation endpoint", pin.RevocationEndpointOrigin, desired.RevocationEndpointOrigin); err != nil {
		return err
	}
	return nil
}

// authorizationParamOptions returns the options for a server's configured
// authorization parameters. Entries are validated when a config is saved, and
// invalid ones are skipped here too because a stored config may not have gone
// through that validation. A parameter the authorization endpoint URL already
// carries is an error: AuthCodeURL would send it twice, which RFC 6749 section
// 3.1 forbids.
func authorizationParamOptions(authorizationEndpoint string, params map[string]string) ([]oauth2.AuthCodeOption, error) {
	if len(params) == 0 {
		return nil, nil
	}
	endpoint, err := url.Parse(authorizationEndpoint)
	if err != nil {
		return nil, fmt.Errorf("invalid authorization endpoint: %w", err)
	}
	endpointParams, err := url.ParseQuery(endpoint.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("invalid authorization endpoint query: %w", err)
	}
	endpointParamNames := make(map[string]bool, len(endpointParams))
	for name := range endpointParams {
		endpointParamNames[strings.ToLower(name)] = true
	}
	opts := make([]oauth2.AuthCodeOption, 0, len(params))
	for _, name := range slices.Sorted(maps.Keys(params)) {
		if config.ValidateMCPAuthorizationParam(name, params[name]) != nil {
			continue
		}
		if endpointParamNames[strings.ToLower(name)] {
			return nil, fmt.Errorf("the authorization endpoint already sets the OAuth authorization parameter %q", name)
		}
		opts = append(opts, oauth2.SetAuthURLParam(name, params[name]))
	}
	return opts, nil
}

// checkIssuerOriginPolicy requires a remote MCP server on another origin to use
// statically configured OAuth credentials if its resolved authorization server
// endpoints share the Mattermost callback origin.
func (m *OAuthManager) checkIssuerOriginPolicy(serverURL string, staticCreds *StaticOAuthCredentials, urls ...string) error {
	if staticCreds != nil && staticCreds.ClientID != "" {
		return nil
	}
	callbackOrigin := strings.ToLower(canonicalOriginFromString(m.callbackURL))
	if callbackOrigin == "" {
		return nil
	}
	if strings.ToLower(canonicalOriginFromString(serverURL)) == callbackOrigin {
		return nil
	}
	for _, rawURL := range urls {
		if rawURL == "" {
			continue
		}
		if strings.ToLower(canonicalOriginFromString(rawURL)) == callbackOrigin {
			return fmt.Errorf("authorization server URL %q shares the Mattermost site origin for a remote MCP server; configure static OAuth client credentials if this is intentional", rawURL)
		}
	}
	return nil
}

// checkIssuerPin enforces trust-on-first-use pinning of the authorization
// server issuer and endpoint origins for an MCP server's OAuth configuration.
// The pin key incorporates the server name, static client ID (empty for
// dynamic registration), and base URL, so updating any of them naturally
// re-pins. When persistPin is false, an existing pin is still verified, but no
// new pin is created or backfilled.
func (m *OAuthManager) checkIssuerPin(serverID, serverURL, staticClientID, issuer, authURL, tokenURL, registrationEndpoint, revocationEndpoint string, persistPin bool) error {
	if issuer == "" {
		return fmt.Errorf("authorization server issuer is empty")
	}
	authOrigin := canonicalOriginFromString(authURL)
	if authOrigin == "" {
		return fmt.Errorf("authorization endpoint %q has no valid origin", authURL)
	}
	tokenOrigin := canonicalOriginFromString(tokenURL)
	if tokenOrigin == "" {
		return fmt.Errorf("token endpoint %q has no valid origin", tokenURL)
	}
	var regOrigin string
	if registrationEndpoint != "" {
		regOrigin = canonicalOriginFromString(registrationEndpoint)
		if regOrigin == "" {
			return fmt.Errorf("registration endpoint %q has no valid origin", registrationEndpoint)
		}
	}
	var revokeOrigin string
	if revocationEndpoint != "" {
		revokeOrigin = canonicalOriginFromString(revocationEndpoint)
		if revokeOrigin == "" {
			return fmt.Errorf("revocation endpoint %q has no valid origin", revocationEndpoint)
		}
	}

	desired := staticIssuerPin{
		Issuer:                      issuer,
		AuthorizationEndpointOrigin: authOrigin,
		TokenEndpointOrigin:         tokenOrigin,
		RegistrationEndpointOrigin:  regOrigin,
		RevocationEndpointOrigin:    revokeOrigin,
	}

	sum := sha256.Sum256([]byte(serverID + "|" + staticClientID + "|" + serverURL))
	pinKey := "mcp_oauth_issuer_pin_v1_" + hex.EncodeToString(sum[:16])

	var pin staticIssuerPin
	err := m.pluginAPI.KVGet(pinKey, &pin)
	if err != nil && !mmapi.IsKVNotFound(err) {
		return fmt.Errorf("failed to load issuer pin: %w", err)
	}
	if pin.Issuer == "" {
		if !persistPin {
			return nil
		}
		won, casErr := m.pluginAPI.KVCompareAndSet(pinKey, nil, &desired)
		if casErr != nil {
			return fmt.Errorf("failed to store issuer pin: %w", casErr)
		}
		if won {
			return nil
		}
		// Another flow stored a pin concurrently; re-read and compare against it.
		var winner staticIssuerPin
		if getErr := m.pluginAPI.KVGet(pinKey, &winner); getErr != nil {
			return fmt.Errorf("failed to load issuer pin: %w", getErr)
		}
		if winner.Issuer == "" {
			return fmt.Errorf("failed to load issuer pin: stored pin is empty")
		}
		pin = winner
	}
	if verifyErr := verifyIssuerPin(pin, desired); verifyErr != nil {
		return verifyErr
	}
	if !pin.hasEndpointOrigins() && persistPin {
		won, casErr := m.pluginAPI.KVCompareAndSet(pinKey, &pin, &desired)
		if casErr != nil {
			return fmt.Errorf("failed to update issuer pin: %w", casErr)
		}
		if !won {
			var winner staticIssuerPin
			if getErr := m.pluginAPI.KVGet(pinKey, &winner); getErr != nil {
				return fmt.Errorf("failed to load issuer pin: %w", getErr)
			}
			if winner.Issuer == "" {
				return fmt.Errorf("failed to load issuer pin: stored pin is empty")
			}
			return verifyIssuerPin(winner, desired)
		}
	}
	return nil
}

// callbackOAuthConfig builds the oauth2 configuration for the code exchange,
// strictly from the session's persisted binding: the persisted token endpoint
// and exactly the client registration the authorization request was made with
// (load-only — never registering, rediscovering, or adopting a different
// client, all of which would either break the exchange or hand material to a
// server that changed its metadata mid-flow).
func (m *OAuthManager) callbackOAuthConfig(session *OAuthSession, staticCreds *StaticOAuthCredentials) (*oauth2.Config, *ClientCredentials, error) {
	var clientCreds *ClientCredentials
	switch {
	case staticCreds != nil && staticCreds.ClientID != "":
		if session.ClientID != "" && staticCreds.ClientID != session.ClientID {
			return nil, nil, fmt.Errorf("configured client ID no longer matches the client this authorization was started with; restart authorization")
		}
		clientCreds = &ClientCredentials{
			ClientID:     staticCreds.ClientID,
			ClientSecret: staticCreds.ClientSecret,
		}
	default:
		stored, err := m.loadClientCredentials(session.ServerURL, session.AuthServerURL, session.TokenEndpoint)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to load client credentials: %w", err)
		}
		if stored == nil || (session.ClientID != "" && stored.ClientID != session.ClientID) {
			return nil, nil, fmt.Errorf("the client registration this authorization was started with is no longer available; restart authorization")
		}
		clientCreds = stored
	}

	// The authorization endpoint is not used during the exchange; only the
	// token endpoint matters here.
	return m.oauthConfigFromCredentials(clientCreds, "", session.TokenEndpoint, session.Scopes), clientCreds, nil
}

func staticCredsClientID(creds *StaticOAuthCredentials) string {
	if creds == nil {
		return ""
	}
	return creds.ClientID
}

// ProcessCallback finishes the authorization flow: it validates state, user,
// and (RFC 9207) issuer, exchanges the code against the token endpoint the
// session was bound to at initiation time, and persists the token. iss is the
// issuer identifier from the authorization response's "iss" query parameter
// (may be empty when the server does not send one).
func (m *OAuthManager) ProcessCallback(ctx context.Context, loggedInUserID, state, code, iss string) (*OAuthSession, error) {
	session, err := m.loadSession(loggedInUserID, state)
	if err != nil {
		return nil, fmt.Errorf("invalid or expired session: %w", err)
	}

	// Always clean up the session when we're done, whether we succeed or fail.
	// The session contains sensitive material (CodeVerifier) that should not
	// linger in the KV store.
	defer func() {
		if delErr := m.deleteSession(loggedInUserID, state); delErr != nil {
			m.pluginAPI.LogError("Failed to delete OAuth session after processing callback")
		}
	}()

	// Validate state
	if session.State == "" || session.State != state {
		return nil, fmt.Errorf("state mismatch")
	}

	// Validate userID
	if session.UserID != loggedInUserID {
		return nil, fmt.Errorf("user ID mismatch: expected %s, got %s", session.UserID, loggedInUserID)
	}

	// A sign-in started before the server was renamed, deleted, or moved to
	// another origin must not store a grant under its name: the grant would
	// be sent to whatever server holds that name now.
	// The same holds for a different server (another configuration ID) now
	// holding the name at the same origin.
	var serverCfg ServerConfig
	serverConfigID := session.ServerConfigID
	if m.serverConfigLookup != nil {
		cfg, ok := m.serverConfigLookup(session.ServerID)
		if !ok || !sameServerOrigin(cfg.BaseURL, session.ServerURL) ||
			(session.ServerConfigID != "" && cfg.ID != "" && cfg.ID != session.ServerConfigID) {
			return nil, fmt.Errorf("the MCP server's configuration changed during sign-in; please sign in again")
		}
		serverCfg = cfg
		if serverConfigID == "" {
			serverConfigID = cfg.ID
		}
	}

	// Sessions created before the binding fields existed cannot be verified
	// against the discovery outcome they were initiated with; re-running
	// discovery here would let a server that swapped its metadata mid-flow
	// receive the code, verifier, and client secret. Fail closed: the user
	// restarts authorization (sessions live only a few minutes, so this can
	// only occur for flows in flight across a plugin upgrade).
	if session.TokenEndpoint == "" || session.ClientID == "" {
		return nil, fmt.Errorf("authorization session predates security binding and cannot be completed; please restart authorization")
	}

	// RFC 9207 issuer verification: when the authorization response carries
	// an iss parameter it must match the issuer the session was bound to
	// exactly (the MCP specification forbids normalization during this
	// comparison); and when the AS metadata advertised iss support at
	// initiation time, the parameter is mandatory (its absence indicates a
	// mix-up attack).
	if iss != "" && iss != session.Issuer {
		return nil, fmt.Errorf("issuer mismatch in authorization response: got %q, expected %q", iss, session.Issuer)
	}
	if iss == "" && session.RequireIss {
		return nil, fmt.Errorf("authorization response is missing the iss parameter required by the authorization server's metadata")
	}

	// Re-derive static credentials from the live plugin config so the secret
	// never needs to be persisted in the KV store session.
	var staticCreds *StaticOAuthCredentials
	if session.StaticClientID != "" && m.serverConfigLookup != nil {
		staticCreds = staticOAuthCreds(serverCfg)
	}

	// Exchange the code against exactly the endpoints and client the session
	// was bound to at initiation time.
	oauthConfig, clientCreds, err := m.callbackOAuthConfig(session, staticCreds)
	if err != nil {
		return nil, fmt.Errorf("failed to create OAuth config: %w", err)
	}

	if session.FallbackDiscovery {
		if pinErr := m.checkIssuerPin(session.ServerID, session.ServerURL, session.StaticClientID, session.Issuer, session.TokenEndpoint, session.TokenEndpoint, "", "", false); pinErr != nil {
			return nil, fmt.Errorf("failed to verify issuer pin: %w", pinErr)
		}
	}

	// Exchange code for token with PKCE and the canonical RFC 8707 resource
	// bound at initiation time.
	exchangeOpts := []oauth2.AuthCodeOption{oauth2.VerifierOption(session.CodeVerifier)}
	if session.ResourceURL != "" {
		exchangeOpts = append(exchangeOpts, oauth2.SetAuthURLParam("resource", session.ResourceURL))
	}
	// Use a client that refuses redirects: the code exchange sends the
	// authorization code, PKCE verifier, and client secret, and the token
	// endpoint the session was pinned to has no reason to redirect them
	// elsewhere.
	ctxWithClient := context.WithValue(ctx, oauth2.HTTPClient, noRedirectClient(m.httpClient))
	token, err := oauthConfig.Exchange(ctxWithClient, code, exchangeOpts...)
	if err != nil {
		return nil, fmt.Errorf("failed to exchange code for token: %w", err)
	}

	if session.FallbackDiscovery {
		if pinErr := m.checkIssuerPin(session.ServerID, session.ServerURL, session.StaticClientID, session.Issuer, session.TokenEndpoint, session.TokenEndpoint, "", "", true); pinErr != nil {
			return nil, fmt.Errorf("failed to persist issuer pin: %w", pinErr)
		}
	}

	// Store the grant pinned to the authorization server and client it was
	// issued by; refreshes go exactly there, never through rediscovery.
	if err := m.storeTokenEnvelope(loggedInUserID, session.ServerID, &storedTokenEnvelope{
		Version:            tokenEnvelopeVersion,
		Token:              token,
		Issuer:             session.Issuer,
		TokenEndpoint:      session.TokenEndpoint,
		AuthServerURL:      session.AuthServerURL,
		ClientID:           clientCreds.ClientID,
		AuthMethod:         clientCreds.TokenEndpointAuthMethod,
		Resource:           session.ResourceURL,
		RevocationEndpoint: session.RevocationEndpoint,
		ServerOrigin:       canonicalOriginFromString(session.ServerURL),
		ServerConfigID:     serverConfigID,
	}); err != nil {
		return nil, fmt.Errorf("failed to save token: %w", err)
	}
	if err := m.DeleteAuthNeededState(loggedInUserID, session.ServerID); err != nil {
		m.pluginAPI.LogWarn("Failed to clear OAuth-needed state after successful callback",
			"userID", loggedInUserID,
			"serverID", session.ServerID,
			"error", err)
	}

	return session, nil
}
