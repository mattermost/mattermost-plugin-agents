// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"golang.org/x/oauth2"
)

func buildSessionKey(userID, state string) string {
	oauthSessionKeyPrefix := "oauth_session"
	return fmt.Sprintf("%s_%s_%s", oauthSessionKeyPrefix, userID, state)
}

func normalizeServerOrigin(raw string) string {
	if origin := canonicalOriginFromString(raw); origin != "" {
		return strings.ToLower(origin)
	}
	return strings.ToLower(raw)
}

// A reset starts a private namespace without deleting registrations that
// other servers at the same origin may still use.
func oauthTrustKey(key, trustID string) string {
	if trustID == "" {
		return key
	}
	return key + "_" + trustID
}

func buildClientCredentialsKey(mcpServerOrigin, authServerURL, tokenEndpointOrigin string) string {
	const oauthClientKeyPrefix = "mcp_oauth_client_v3"
	origin := normalizeServerOrigin(mcpServerOrigin)
	tokenOrigin := normalizeServerOrigin(tokenEndpointOrigin)
	hash := sha256.Sum256([]byte(origin + "|" + authServerURL + "|" + tokenOrigin))
	return fmt.Sprintf("%s_%s", oauthClientKeyPrefix, hex.EncodeToString(hash[:]))
}

func buildLegacyClientCredentialsKey(authServerURL string) string {
	const oauthClientKeyPrefix = "mcp_oauth_client_v2"
	hash := sha256.Sum256([]byte(authServerURL))
	return fmt.Sprintf("%s_%s", oauthClientKeyPrefix, hex.EncodeToString(hash[:]))
}

func buildTokenKey(userID, serverID string) string {
	prefix := "mcp_oauth_token_v1"
	return fmt.Sprintf("%s_%s_%s", prefix, userID, serverID)
}

func buildAuthNeededKey(userID, serverID string) string {
	prefix := "mcp_oauth_needed_v1"
	return fmt.Sprintf("%s_%s_%s", prefix, userID, serverID)
}

type OAuthNeededState struct {
	AuthURL string    `json:"authURL"`
	SeenAt  time.Time `json:"seenAt"`
}

// tokenEnvelopeVersion is the current storedTokenEnvelope version.
const tokenEnvelopeVersion = 1

// storedTokenEnvelope pins an OAuth grant to the authorization server it was
// issued by. Refreshes go to exactly the pinned token endpoint with exactly
// the pinned client — never through rediscovery — so a compromised MCP server
// that starts advertising a different authorization server can neither
// receive the refresh token nor the client secret.
//
// Version 0 (a bare oauth2.Token, written before the envelope existed) is
// still readable, but it carries nothing that ties it to a server, so it is
// never used: the user signs in again (see loadGrantForServer).
type storedTokenEnvelope struct {
	Version int           `json:"version"`
	Token   *oauth2.Token `json:"token"`
	// Issuer is the authorization server's issuer identifier.
	Issuer string `json:"issuer,omitempty"`
	// TokenEndpoint is the only endpoint refreshes may be sent to.
	TokenEndpoint string `json:"tokenEndpoint,omitempty"`
	// AuthServerURL keys the stored client credentials.
	AuthServerURL string `json:"authServerURL,omitempty"`
	// ClientID is the client the grant was issued to; refresh credentials
	// must match it.
	ClientID string `json:"clientID,omitempty"`
	// AuthMethod is the RFC 7591 token endpoint auth method ("none" for
	// public clients).
	AuthMethod string `json:"authMethod,omitempty"`
	// Resource is the canonical RFC 8707 resource the grant is bound to.
	Resource string `json:"resource,omitempty"`
	// RevocationEndpoint is the authorization server's RFC 7009 revocation
	// endpoint, when it advertised one. Disconnecting revokes the grant there
	// so access is actually cut off at the provider, not just locally. Empty
	// for grants stored before this field existed (revocation is skipped) or
	// when the AS advertises no revocation endpoint.
	RevocationEndpoint string `json:"revocationEndpoint,omitempty"`
	// ServerOrigin is the canonical origin of the configured MCP server URL
	// the sign-in was started for (not the server-advertised resource). A
	// grant is only used while the server under its name still has this
	// origin, so a server moved to another host never receives grants issued
	// for the old one, whatever order config saves, cleanup, and sign-ins
	// complete in. Empty for grants stored before the field existed; see
	// loadGrantForServer for how those are bound.
	ServerOrigin string `json:"serverOrigin,omitempty"`
	// ServerConfigID is the stable ID of the server configuration the
	// sign-in was for. A grant is only used by the server with this ID, so a
	// different server later given the same name at the same origin never
	// receives it. Empty for grants stored before the field existed (bound to
	// the current server's ID when first loaded) and for servers saved before
	// server IDs existed.
	ServerConfigID string `json:"serverConfigID,omitempty"`
	OAuthTrustID   string `json:"oauthTrustID,omitempty"`
}

// loadTokenEnvelope retrieves the stored OAuth grant for a user and server.
// It returns nil when no grant exists. The raw stored bytes are returned
// alongside so callers can perform exact compare-and-set/delete against the
// snapshot they observed (avoiding a re-marshal that might not reproduce the
// stored bytes). Pre-envelope grants (bare oauth2.Token values) are returned
// as a Version 0 envelope. The key is read exactly once so a concurrent write
// between reads cannot be misclassified.
func (m *OAuthManager) loadTokenEnvelope(userID, serverID string) (*storedTokenEnvelope, []byte, error) {
	tokenKey := buildTokenKey(userID, serverID)

	var raw []byte
	if err := m.pluginAPI.KVGet(tokenKey, &raw); err != nil {
		if mmapi.IsKVNotFound(err) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("failed to retrieve token from KV store: %w", err)
	}
	if len(raw) == 0 {
		return nil, nil, nil
	}

	// Decode the single snapshot as a versioned envelope first.
	var envelope storedTokenEnvelope
	if err := json.Unmarshal(raw, &envelope); err == nil && envelope.Version > 0 {
		if envelope.Version != tokenEnvelopeVersion {
			// Fail closed for unknown versions (a newer node's v2 record):
			// treating it as v1 would silently ignore binding fields it
			// requires. NOTE for whoever introduces v2: during a rolling
			// upgrade, nodes still on v1 will error here for every grant a
			// v2 node has rewritten — plan the migration so v2 records are
			// only written once the whole cluster can read them (or make v2
			// additive and bump the version lazily).
			return nil, raw, fmt.Errorf("unsupported token envelope version %d (expected %d)", envelope.Version, tokenEnvelopeVersion)
		}
		if envelope.Token == nil || envelope.Token.AccessToken == "" {
			return nil, raw, nil
		}
		return &envelope, raw, nil
	}

	// Legacy layout: the same snapshot holds a bare oauth2.Token.
	var legacy oauth2.Token
	if err := json.Unmarshal(raw, &legacy); err != nil || legacy.AccessToken == "" {
		return nil, raw, nil
	}
	return &storedTokenEnvelope{Version: 0, Token: &legacy}, raw, nil
}

// storeTokenEnvelope persists an OAuth grant with its authorization server
// binding.
func (m *OAuthManager) storeTokenEnvelope(userID, serverID string, envelope *storedTokenEnvelope) error {
	if err := m.pluginAPI.KVSet(buildTokenKey(userID, serverID), envelope); err != nil {
		return fmt.Errorf("failed to store token in KV store: %w", err)
	}
	return nil
}

// casTokenEnvelope atomically replaces the stored grant only if the current
// bytes still equal oldRaw (the exact snapshot the caller observed). Returns
// false when another writer won.
func (m *OAuthManager) casTokenEnvelope(userID, serverID string, oldRaw []byte, updated *storedTokenEnvelope) (bool, error) {
	newRaw, err := json.Marshal(updated)
	if err != nil {
		return false, fmt.Errorf("failed to marshal token envelope: %w", err)
	}
	return m.pluginAPI.KVCompareAndSet(buildTokenKey(userID, serverID), oldRaw, newRaw)
}

// casDeleteTokenEnvelope atomically deletes the stored grant only if the
// current bytes still equal oldRaw. Returns false when another writer won.
func (m *OAuthManager) casDeleteTokenEnvelope(userID, serverID string, oldRaw []byte) (bool, error) {
	return m.pluginAPI.KVCompareAndSet(buildTokenKey(userID, serverID), oldRaw, nil)
}

const (
	// refreshLeaseTTL bounds how long a per-grant refresh lease is held; it
	// exceeds oauthPrepTimeout so a node actively refreshing keeps the lease
	// for the whole attempt, while a crashed holder's lease auto-expires.
	refreshLeaseTTL = 35 * time.Second
	// refreshLeaseWait caps how long a node blocks waiting for another node's
	// in-flight refresh. TokenSource runs under the SDK's connection-wide
	// send lock, so this is deliberately short.
	refreshLeaseWait = 2 * time.Second
)

func buildRefreshLeaseKey(userID, serverID string) string {
	return fmt.Sprintf("mcp_oauth_refresh_lease_v1_%s_%s", userID, serverID)
}

// acquireRefreshLease attempts to take the per-grant refresh lease. It
// succeeds only when no unexpired lease exists (atomic create with TTL).
func (m *OAuthManager) acquireRefreshLease(userID, serverID, leaseID string) (bool, error) {
	return m.pluginAPI.KVCompareAndSetWithExpiry(buildRefreshLeaseKey(userID, serverID), nil, leaseID, refreshLeaseTTL)
}

// releaseRefreshLease drops the lease if we still hold it.
func (m *OAuthManager) releaseRefreshLease(userID, serverID, leaseID string) {
	if _, err := m.pluginAPI.KVCompareAndSet(buildRefreshLeaseKey(userID, serverID), leaseID, nil); err != nil {
		m.pluginAPI.LogWarn("Failed to release MCP OAuth refresh lease", "userID", userID, "serverID", serverID, "error", err)
	}
}

// grantBindAttempts bounds how often loadGrantForServer retries binding a
// legacy grant that a concurrent write keeps changing.
const grantBindAttempts = 3

// loadGrantForServer loads the user's grant for a server, but only one issued
// for that server: the server's configured origin and, when both carry one,
// its configuration ID must match the ones the grant was issued for. Any
// other grant is treated as absent, so the user is asked to sign in again and
// the grant is never sent to a server it was not issued for.
//
// Grants stored before the binding fields existed are bound with a
// compare-and-set the first time they are loaded, so existing users stay
// signed in across the upgrade: the origin comes from the grant's RFC 8707
// resource when it has one (the configured server URL at sign-in, or the
// protected-resource metadata resource, which must equal it), else from the
// current configuration; the configuration ID comes from the current
// configuration. A legacy grant whose resource names another origin is not
// used. Pre-envelope (version 0) grants carry nothing that ties them to a
// server and are never used.
func (m *OAuthManager) loadGrantForServer(userID string, server ServerConfig) (*storedTokenEnvelope, []byte, error) {
	for range grantBindAttempts {
		envelope, raw, err := m.loadTokenEnvelope(userID, server.Name)
		if err != nil {
			return nil, nil, err
		}
		if envelope == nil || envelope.Version == 0 || envelope.OAuthTrustID != server.OAuthTrustID {
			return nil, nil, nil
		}

		bound := *envelope
		if bound.ServerOrigin == "" {
			bound.ServerOrigin = canonicalOriginFromString(bound.Resource)
			if bound.ServerOrigin == "" {
				bound.ServerOrigin = canonicalOriginFromString(server.BaseURL)
			}
			if bound.ServerOrigin == "" {
				return nil, nil, nil
			}
		}
		if originChanged(bound.ServerOrigin, server.BaseURL) {
			return nil, nil, nil
		}
		if bound.ServerConfigID == "" {
			bound.ServerConfigID = server.ID
		} else if server.ID != "" && bound.ServerConfigID != server.ID {
			return nil, nil, nil
		}

		if bound.ServerOrigin == envelope.ServerOrigin && bound.ServerConfigID == envelope.ServerConfigID {
			return envelope, raw, nil
		}
		if _, err := m.casTokenEnvelope(userID, server.Name, raw, &bound); err != nil {
			return nil, nil, fmt.Errorf("failed to bind stored grant to its server: %w", err)
		}
		// Reload whether or not this write won, so the caller holds the
		// stored bytes for its own compare-and-set.
	}
	return nil, nil, nil
}

// HasStoredToken returns true when an OAuth token exists for the user and
// server that may be used with the server's current URL. It does not refresh
// the token or contact upstream.
func (m *OAuthManager) HasStoredToken(userID string, serverConfig ServerConfig) (bool, error) {
	envelope, _, err := m.loadGrantForServer(userID, serverConfig)
	if err != nil {
		return false, err
	}
	if envelope == nil || envelope.Token == nil {
		return false, nil
	}
	// Consider a token present even if it might be expired — the caller only
	// needs to know whether the user has ever authenticated with this server.
	return true, nil
}

const oauthNeededStateTTL = 24 * time.Hour

func (m *OAuthManager) LoadAuthNeededState(userID, serverID string) (*OAuthNeededState, error) {
	authNeededKey := buildAuthNeededKey(userID, serverID)

	var state OAuthNeededState
	err := m.pluginAPI.KVGet(authNeededKey, &state)
	if err != nil {
		if mmapi.IsKVNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to retrieve OAuth-needed state from KV store: %w", err)
	}

	if state.AuthURL == "" {
		return nil, nil
	}

	return &state, nil
}

func (m *OAuthManager) StoreAuthNeededState(userID, serverID, authURL string) error {
	authNeededKey := buildAuthNeededKey(userID, serverID)
	state := &OAuthNeededState{
		AuthURL: authURL,
		SeenAt:  time.Now(),
	}

	if err := m.pluginAPI.KVSetWithExpiry(authNeededKey, state, oauthNeededStateTTL); err != nil {
		return fmt.Errorf("failed to store OAuth-needed state: %w", err)
	}

	return nil
}

func (m *OAuthManager) DeleteAuthNeededState(userID, serverID string) error {
	authNeededKey := buildAuthNeededKey(userID, serverID)
	if err := m.pluginAPI.KVDelete(authNeededKey); err != nil {
		return fmt.Errorf("failed to delete OAuth-needed state: %w", err)
	}
	return nil
}

func (m *OAuthManager) deleteToken(userID, serverID string) error {
	tokenKey := buildTokenKey(userID, serverID)
	if err := m.pluginAPI.KVDelete(tokenKey); err != nil {
		return fmt.Errorf("failed to delete token from KV store: %w", err)
	}
	return nil
}

// DeleteUserToken removes the stored OAuth token for a user and server,
// effectively disconnecting the user from that MCP server. It first makes a
// best-effort RFC 7009 revocation at the authorization server so the grant is
// actually invalidated at the provider (not just in our KV store); revocation
// failures never block the local delete.
func (m *OAuthManager) DeleteUserToken(ctx context.Context, userID, serverID string) error {
	m.revokeGrantBeforeDelete(ctx, userID, serverID)

	tokenErr := m.deleteToken(userID, serverID)
	authNeededErr := m.DeleteAuthNeededState(userID, serverID)
	return errors.Join(tokenErr, authNeededErr)
}

type ClientCredentials struct {
	ClientID            string    `json:"clientID"`
	ClientSecret        string    `json:"clientSecret"`
	ServerURL           string    `json:"serverURL"`
	MCPServerOrigin     string    `json:"mcpServerOrigin,omitempty"`
	TokenEndpointOrigin string    `json:"tokenEndpointOrigin,omitempty"`
	CreatedAt           time.Time `json:"createdAt"`
	// TokenEndpointAuthMethod is the RFC 7591 auth method returned by dynamic
	// client registration. "none" identifies a public client, whose empty
	// secret is valid. Empty means the pre-existing default
	// (client_secret_basic).
	TokenEndpointAuthMethod string `json:"tokenEndpointAuthMethod,omitempty"`
	// SecretExpiresAt is the RFC 7591 client_secret_expires_at (Unix seconds,
	// 0 = never expires). Expired credentials are treated as absent so a new
	// registration replaces them instead of failing token exchanges.
	SecretExpiresAt int64 `json:"secretExpiresAt,omitempty"`
}

// isPublicClient reports whether the registration produced a public client
// (RFC 7591 token_endpoint_auth_method "none"), which legitimately has no
// client secret.
func (c *ClientCredentials) isPublicClient() bool {
	return c.TokenEndpointAuthMethod == "none"
}

func (m *OAuthManager) loadClientCredentialsAtKey(credKey, expectedOrigin, authServerURL, expectedTokenOrigin string) (*ClientCredentials, error) {
	var creds ClientCredentials
	err := m.pluginAPI.KVGet(credKey, &creds)
	if err != nil {
		if mmapi.IsKVNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to retrieve client credentials from KV store: %w", err)
	}

	if creds.ClientID == "" || (creds.ClientSecret == "" && !creds.isPublicClient()) {
		// If no credentials are found, return nil to indicate no credentials
		// exist. Public clients (token_endpoint_auth_method "none")
		// legitimately have no secret.
		return nil, nil
	}

	if creds.SecretExpiresAt > 0 && time.Now().Unix() >= creds.SecretExpiresAt {
		// The registered secret expired; treat the credentials as absent so
		// the caller registers a fresh client instead of failing exchanges.
		return nil, nil
	}

	// Verify stored authorization server URL, MCP server origin, and token endpoint origin match.
	if creds.ServerURL != authServerURL {
		return nil, fmt.Errorf("server URL mismatch in stored credentials (possible hash collision)")
	}
	if expectedOrigin != "" && creds.MCPServerOrigin != expectedOrigin {
		return nil, fmt.Errorf("server origin mismatch in stored credentials (possible hash collision)")
	}
	if expectedTokenOrigin != "" && creds.TokenEndpointOrigin != expectedTokenOrigin {
		return nil, fmt.Errorf("token endpoint origin mismatch in stored credentials (possible hash collision)")
	}

	return &creds, nil
}

func (m *OAuthManager) loadClientCredentials(mcpServerOrigin, authServerURL, tokenEndpoint, trustID string) (*ClientCredentials, error) {
	normalizedOrigin := normalizeServerOrigin(mcpServerOrigin)
	normalizedTokenOrigin := normalizeServerOrigin(tokenEndpoint)
	return m.loadClientCredentialsAtKey(
		oauthTrustKey(buildClientCredentialsKey(normalizedOrigin, authServerURL, normalizedTokenOrigin), trustID),
		normalizedOrigin,
		authServerURL,
		normalizedTokenOrigin,
	)
}

func (m *OAuthManager) loadLegacyClientCredentials(authServerURL string) (*ClientCredentials, error) {
	return m.loadClientCredentialsAtKey(buildLegacyClientCredentialsKey(authServerURL), "", authServerURL, "")
}

// loadClientCredentialsForGrant loads client credentials for an existing grant,
// preferring the origin-scoped registration and falling back to the legacy
// authorization-server-only entry only when its client ID matches the grant's.
func (m *OAuthManager) loadClientCredentialsForGrant(mcpServerOrigin string, grant *storedTokenEnvelope) (*ClientCredentials, error) {
	if mcpServerOrigin != "" && grant.TokenEndpoint != "" {
		creds, err := m.loadClientCredentials(mcpServerOrigin, grant.AuthServerURL, grant.TokenEndpoint, grant.OAuthTrustID)
		if err != nil {
			return nil, err
		}
		if creds != nil && (grant.ClientID == "" || creds.ClientID == grant.ClientID) {
			return creds, nil
		}
	}
	if grant.ClientID == "" || grant.OAuthTrustID != "" {
		return nil, nil
	}
	legacy, err := m.loadLegacyClientCredentials(grant.AuthServerURL)
	if err != nil {
		return nil, err
	}
	if legacy != nil && legacy.ClientID == grant.ClientID {
		return legacy, nil
	}
	return nil, nil
}

func (m *OAuthManager) storeClientCredentials(mcpServerOrigin, tokenEndpoint, trustID string, creds *ClientCredentials) error {
	normalizedOrigin := normalizeServerOrigin(mcpServerOrigin)
	normalizedTokenOrigin := normalizeServerOrigin(tokenEndpoint)
	stored := *creds
	stored.MCPServerOrigin = normalizedOrigin
	stored.TokenEndpointOrigin = normalizedTokenOrigin
	credKey := oauthTrustKey(buildClientCredentialsKey(normalizedOrigin, stored.ServerURL, normalizedTokenOrigin), trustID)

	credData, err := json.Marshal(&stored) //nolint:gosec // OAuth client credentials are persisted to the plugin KV store by design.
	if err != nil {
		return fmt.Errorf("failed to marshal client credentials: %w", err)
	}

	if err := m.pluginAPI.KVSet(credKey, credData); err != nil {
		return fmt.Errorf("failed to store client credentials: %w", err)
	}

	return nil
}

type OAuthSession struct {
	UserID    string `json:"userID"`
	ServerID  string `json:"serverID"`
	ServerURL string `json:"serverURL"`
	// ServerConfigID is the stable ID of the server configuration the
	// sign-in was started for (ServerID holds its name).
	ServerConfigID    string    `json:"serverConfigID,omitempty"`
	OAuthTrustID      string    `json:"oauthTrustID,omitempty"`
	ServerMetadataURL string    `json:"serverMetadataURL"`
	CodeVerifier      string    `json:"codeVerifier"`
	State             string    `json:"state"`
	StaticClientID    string    `json:"staticClientID,omitempty"`
	CreatedAt         time.Time `json:"createdAt"`

	// Binding of the authorization request to the discovery outcome at
	// initiation time. ProcessCallback exchanges the code against these
	// persisted values instead of re-running discovery, so a server that
	// swaps its advertised authorization server metadata mid-flow cannot
	// redirect the code, verifier, or client secret to a different host.
	// Empty on sessions created before the fields existed (an in-flight
	// upgrade), in which case the callback falls back to re-discovery.
	Issuer        string   `json:"issuer,omitempty"`
	RequireIss    bool     `json:"requireIss,omitempty"` // AS advertises RFC 9207 support: iss must be present and match
	AuthServerURL string   `json:"authServerURL,omitempty"`
	TokenEndpoint string   `json:"tokenEndpoint,omitempty"`
	ResourceURL   string   `json:"resourceURL,omitempty"` // canonical RFC 8707 resource
	Scopes        []string `json:"scopes,omitempty"`
	// ClientID and AuthMethod pin the exact client registration the
	// authorization request was made with; the callback refuses to exchange
	// with any other client.
	ClientID   string `json:"clientID,omitempty"`
	AuthMethod string `json:"authMethod,omitempty"`
	// RevocationEndpoint is the AS's RFC 7009 revocation endpoint, carried
	// into the stored grant so disconnect can revoke at the provider.
	RevocationEndpoint string `json:"revocationEndpoint,omitempty"`
	// FallbackDiscovery reports whether initiation fell back to conventional
	// endpoints because authorization server metadata could not be fetched.
	// When true, the issuer pin is persisted only after the code exchange succeeds.
	FallbackDiscovery bool `json:"fallbackDiscovery,omitempty"`
}

// Unlike the other loaders, a missing key surfaces as an error here:
// ProcessCallback nil-derefs the returned session unguarded.
func (m *OAuthManager) loadSession(userID, state string) (*OAuthSession, error) {
	sessionKey := buildSessionKey(userID, state)

	var session OAuthSession
	err := m.pluginAPI.KVGet(sessionKey, &session)
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve OAuth session from KV store: %w", err)
	}

	if session.UserID == "" || session.ServerID == "" || session.CodeVerifier == "" {
		// If no session is found, return nil to indicate no session exists
		return nil, nil
	}

	return &session, nil
}

const oauthSessionTTL = 10 * time.Minute

func (m *OAuthManager) storeSession(session *OAuthSession) error {
	sessionKey := buildSessionKey(session.UserID, session.State)

	if err := m.pluginAPI.KVSetWithExpiry(sessionKey, session, oauthSessionTTL); err != nil {
		return fmt.Errorf("failed to store OAuth session: %w", err)
	}

	return nil
}

func (m *OAuthManager) deleteSession(userID, state string) error {
	sessionKey := buildSessionKey(userID, state)
	if err := m.pluginAPI.KVDelete(sessionKey); err != nil {
		return fmt.Errorf("failed to delete OAuth session: %w", err)
	}
	return nil
}
