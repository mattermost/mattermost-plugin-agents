// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package config

import (
	"cmp"
	"errors"
	"fmt"
	"net/textproto"
	"regexp"
	"strings"
)

const (
	MCPToolPolicyAsk               = "ask"
	MCPToolPolicyAutoRunInDM       = "auto_run_in_dm"
	MCPToolPolicyAutoRunEverywhere = "auto_run_everywhere"

	// MCPEmbeddedServerOrigin is the runtime ServerOrigin for the embedded
	// Mattermost MCP server (matches mcp.EmbeddedClientKey).
	MCPEmbeddedServerOrigin = "embedded://mattermost"
)

// PluginServerOrigin returns the runtime ServerOrigin for a plugin-registered
// MCP server. Identity is keyed by PluginID only — Path is not part of the origin.
func PluginServerOrigin(pluginID string) string {
	return pluginServerOriginPrefix + pluginID
}

const pluginServerOriginPrefix = "plugin://"

// PluginIDFromOrigin returns the plugin ID of a PluginServerOrigin, and false
// for any other origin.
func PluginIDFromOrigin(origin string) (string, bool) {
	pluginID, ok := strings.CutPrefix(origin, pluginServerOriginPrefix)
	return pluginID, ok && pluginID != ""
}

// MCPToolConfig represents per-tool configuration for an MCP server.
type MCPToolConfig struct {
	Name string `json:"name"`
	// Policy is "auto_run_in_dm", "auto_run_everywhere" or "ask". Empty means
	// the admin configured the tool (enabled state, override) without choosing
	// a policy, so the tool keeps its default policy.
	Policy                       string `json:"policy"`
	Enabled                      bool   `json:"enabled"`
	RetrievalDescriptionOverride string `json:"retrieval_description_override,omitempty"`
}

// IsValidMCPToolPolicy reports whether policy is a recognized MCP tool
// approval policy value ("ask", "auto_run_in_dm", or "auto_run_everywhere").
func IsValidMCPToolPolicy(policy string) bool {
	return policy == MCPToolPolicyAsk ||
		policy == MCPToolPolicyAutoRunInDM ||
		policy == MCPToolPolicyAutoRunEverywhere
}

// IsToolPolicyAutoRunInDM returns true when the policy auto-executes in a DM
// without user approval. Both auto_run_in_dm (DM-only) and auto_run_everywhere
// satisfy this; the difference is whether the tool also auto-runs in channels.
func IsToolPolicyAutoRunInDM(policy string) bool {
	return policy == MCPToolPolicyAutoRunInDM || policy == MCPToolPolicyAutoRunEverywhere
}

// IsToolPolicyAutoRunEverywhere returns true only for policies that auto-execute
// without approval regardless of conversation context (DM or channel).
func IsToolPolicyAutoRunEverywhere(policy string) bool {
	return policy == MCPToolPolicyAutoRunEverywhere
}

// MCPEmbeddedServerConfig contains configuration for the embedded MCP server
type MCPEmbeddedServerConfig struct {
	// ID is the ABAC policy identity; runtime tool origin is MCPEmbeddedServerOrigin.
	ID string `json:"id,omitempty"`
	// Enabled is a legacy toggle the runtime ignores: the embedded server is
	// available whenever it exists. Admin saves still write true so older
	// plugin versions in a rolling upgrade keep it on.
	Enabled     bool            `json:"enabled"`
	ToolConfigs []MCPToolConfig `json:"tool_configs,omitempty"`
}

// MCPConfig contains the configuration for the MCP servers
type MCPConfig struct {
	// Enabled is a legacy toggle nothing reads: MCP cannot be turned off.
	// Admin saves still write true for older plugin versions.
	Enabled            bool                    `json:"enabled"`
	EnablePluginServer bool                    `json:"enablePluginServer"`
	Servers            []MCPServerConfig       `json:"servers"`
	PluginServers      []PluginServerConfig    `json:"plugin_servers,omitempty"`
	EmbeddedServer     MCPEmbeddedServerConfig `json:"embeddedServer"`
	IdleTimeoutMinutes int                     `json:"idleTimeoutMinutes"`
}

// MCPServerConfig contains the configuration for a single MCP server
type MCPServerConfig struct {
	// ID is the immutable, never-reused ABAC policy identity; it survives Name/BaseURL
	// edits. OAuth keying (Name) and tool origin (BaseURL) are separate identity systems.
	ID      string            `json:"id,omitempty"`
	Name    string            `json:"name"`
	Enabled bool              `json:"enabled"`
	BaseURL string            `json:"baseURL"`
	Headers map[string]string `json:"headers,omitempty"`

	// Description is admin-written text telling agents what the server is
	// for, shown to users who have not connected it yet. It is the only
	// description agents see: text the server reports about itself is
	// never shared across users.
	Description string `json:"description,omitempty"`

	// DMOnly limits the server's tools to the requester's direct message with
	// an agent, for servers whose output must not reach a shared channel.
	DMOnly bool `json:"dmOnly,omitempty"`

	// ServiceAccountHeaders are static headers (e.g. a PAT Authorization header)
	// sent in place of per-user OAuth on service-account-mode connections.
	ServiceAccountHeaders map[string]string `json:"serviceAccountHeaders,omitempty"`

	ClientID     string `json:"clientID,omitempty"`
	ClientSecret string `json:"clientSecret,omitempty"`

	// AuthorizationParams are extra query parameters added to the OAuth
	// authorization URL, such as access_type=offline. They are not secret and
	// are not sent on the token or refresh requests. See
	// ValidateMCPAuthorizationParam for the entries that are accepted.
	AuthorizationParams map[string]string `json:"authorizationParams,omitempty"`

	ToolConfigs []MCPToolConfig `json:"tool_configs,omitempty"`
}

// MaxMCPAuthorizationParams, MaxMCPAuthorizationParamNameBytes, and
// MaxMCPAuthorizationParamValueBytes bound per-server OAuth authorization
// parameters so stored configs and 302 redirect URLs stay bounded.
const (
	MaxMCPAuthorizationParams          = 16
	MaxMCPAuthorizationParamNameBytes  = 64
	MaxMCPAuthorizationParamValueBytes = 1024
)

// reservedMCPAuthorizationParams are the authorization request parameters the
// OAuth flow sets or depends on. Overriding one would break the flow or its
// CSRF, PKCE, or audience protections: the callback only reads a query response
// (response_mode), and a request object can replace the other parameters
// (request, request_uri).
var reservedMCPAuthorizationParams = map[string]bool{
	"response_type":         true,
	"client_id":             true,
	"redirect_uri":          true,
	"state":                 true,
	"scope":                 true,
	"code_challenge":        true,
	"code_challenge_method": true,
	"resource":              true,
	"response_mode":         true,
	"request":               true,
	"request_uri":           true,
}

// mcpAuthorizationParamName is the RFC 6749 section 8.2 parameter name syntax.
var mcpAuthorizationParamName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ValidateMCPAuthorizationParam reports why an entry cannot be sent on the
// authorization URL. The error completes a sentence about the server. Reserved
// names are matched ignoring case and surrounding whitespace; other names and
// values must be valid exactly as stored, because they are sent unchanged.
func ValidateMCPAuthorizationParam(name, value string) error {
	switch {
	case strings.TrimSpace(name) == "":
		return errors.New("has an OAuth authorization parameter with an empty name")
	case reservedMCPAuthorizationParams[strings.ToLower(strings.TrimSpace(name))]:
		return fmt.Errorf("cannot set the reserved OAuth authorization parameter %q", name)
	case len(name) > MaxMCPAuthorizationParamNameBytes:
		return fmt.Errorf("has an OAuth authorization parameter name %q longer than %d bytes", name, MaxMCPAuthorizationParamNameBytes)
	case !mcpAuthorizationParamName.MatchString(name):
		return fmt.Errorf("has an OAuth authorization parameter with the invalid name %q", name)
	case strings.TrimSpace(value) == "":
		return fmt.Errorf("has an empty value for the OAuth authorization parameter %q", name)
	case strings.TrimSpace(value) != value:
		return fmt.Errorf("has leading or trailing whitespace in the value for the OAuth authorization parameter %q", name)
	case len(value) > MaxMCPAuthorizationParamValueBytes:
		return fmt.Errorf("has a value for the OAuth authorization parameter %q longer than %d bytes", name, MaxMCPAuthorizationParamValueBytes)
	}
	return nil
}

// GetToolPolicy returns the policy and enabled state for a tool.
// If the receiver is nil or the tool name is empty, it returns ("ask", false).
// If no matching config entry exists, it returns ("ask", true) — unconfigured
// tools default to enabled with ask policy. Invalid or empty policies are
// normalized to "ask". When duplicate entries exist the last matching entry wins.
func (s *MCPServerConfig) GetToolPolicy(toolName string) (string, bool) {
	return s.GetToolPolicyOrDefault(toolName, MCPToolPolicyAsk)
}

// GetToolPolicyOrDefault is GetToolPolicy with defaultPolicy, instead of ask,
// for an enabled server's tools that have no config entry or whose entry has
// an empty policy. An invalid defaultPolicy is normalized to "ask".
func (s *MCPServerConfig) GetToolPolicyOrDefault(toolName, defaultPolicy string) (string, bool) {
	if s == nil || toolName == "" {
		return MCPToolPolicyAsk, false
	}

	if !s.Enabled {
		return MCPToolPolicyAsk, false
	}

	policy := defaultPolicy
	enabled := true

	for _, tc := range s.ToolConfigs {
		if tc.Name == toolName {
			policy = cmp.Or(tc.Policy, defaultPolicy)
			enabled = tc.Enabled
		}
	}

	if !IsToolPolicyAutoRunInDM(policy) && policy != MCPToolPolicyAsk {
		policy = MCPToolPolicyAsk
	}

	return policy, enabled
}

// IsToolAutoRunInDM returns true when the tool is enabled and configured to
// auto-run in a DM (either the DM-only or everywhere policy).
func (s *MCPServerConfig) IsToolAutoRunInDM(toolName string) bool {
	policy, enabled := s.GetToolPolicy(toolName)
	return IsToolPolicyAutoRunInDM(policy) && enabled
}

// EffectiveServiceAccountHeaders returns the ServiceAccountHeaders entries with a
// non-blank name and value, trimmed of surrounding whitespace and keyed by their
// canonical MIME form; blank or padded System Console rows would make Go's HTTP
// transport reject the whole request. Because http.Header canonicalizes names on
// the wire, collisions are case-insensitive: entries whose canonical names collide
// are ambiguous, so all of them are dropped instead of letting map iteration order
// pick the winner.
func (s *MCPServerConfig) EffectiveServiceAccountHeaders() map[string]string {
	if s == nil {
		return nil
	}

	counts := make(map[string]int, len(s.ServiceAccountHeaders))
	for name, value := range s.ServiceAccountHeaders {
		canonicalName := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(name))
		if canonicalName == "" || strings.TrimSpace(value) == "" {
			continue
		}
		counts[canonicalName]++
	}

	var headers map[string]string
	for name, value := range s.ServiceAccountHeaders {
		canonicalName := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(name))
		trimmedValue := strings.TrimSpace(value)
		if canonicalName == "" || trimmedValue == "" || counts[canonicalName] > 1 {
			continue
		}
		if headers == nil {
			headers = make(map[string]string, len(counts))
		}
		headers[canonicalName] = trimmedValue
	}
	return headers
}

// HasServiceAccountAuth reports whether this server has at least one usable
// service account header. Enabled is intentionally ignored.
func (s *MCPServerConfig) HasServiceAccountAuth() bool {
	return len(s.EffectiveServiceAccountHeaders()) > 0
}

// ServerIDByOrigin maps a runtime ServerOrigin to the stable server ID.
// Origins are BaseURL (external), MCPEmbeddedServerOrigin (embedded), or
// PluginServerOrigin(PluginID) (plugin). ID-less servers are omitted; on
// duplicate origins the last entry wins (matching filterToolsByConfig);
// disabled servers are included because policy CRUD needs the mapping
// regardless of enablement.
func (c *MCPConfig) ServerIDByOrigin() map[string]string {
	out := make(map[string]string, len(c.Servers)+len(c.PluginServers)+1)
	for i := range c.Servers {
		if c.Servers[i].ID == "" {
			continue
		}
		out[c.Servers[i].BaseURL] = c.Servers[i].ID
	}
	if c.EmbeddedServer.ID != "" {
		out[MCPEmbeddedServerOrigin] = c.EmbeddedServer.ID
	}
	for i := range c.PluginServers {
		if c.PluginServers[i].ID == "" || c.PluginServers[i].PluginID == "" {
			continue
		}
		out[PluginServerOrigin(c.PluginServers[i].PluginID)] = c.PluginServers[i].ID
	}
	return out
}

// OriginByServerID is the inverse of ServerIDByOrigin.
func (c *MCPConfig) OriginByServerID() map[string]string {
	out := make(map[string]string, len(c.Servers)+len(c.PluginServers)+1)
	for i := range c.Servers {
		if c.Servers[i].ID == "" {
			continue
		}
		out[c.Servers[i].ID] = c.Servers[i].BaseURL
	}
	if c.EmbeddedServer.ID != "" {
		out[c.EmbeddedServer.ID] = MCPEmbeddedServerOrigin
	}
	for i := range c.PluginServers {
		if c.PluginServers[i].ID == "" || c.PluginServers[i].PluginID == "" {
			continue
		}
		out[c.PluginServers[i].ID] = PluginServerOrigin(c.PluginServers[i].PluginID)
	}
	return out
}

// ErrMCPServerIDConflict is returned when the config being written contains
// duplicate non-empty MCP server IDs, or when an incoming embedded server ID
// differs from the stored ID.
var ErrMCPServerIDConflict = errors.New("MCP server identity conflict")

// ReconcileMCPConfigIDs reconciles MCP identity on config save. PluginServers are
// server-owned and always carried forward from prev, never accepted from the client.
// Only the config being written is checked for duplicate IDs; duplicates in prev alone are not a conflict.
func ReconcileMCPConfigIDs(next, prev MCPConfig) (MCPConfig, error) {
	next.PluginServers = append([]PluginServerConfig(nil), prev.PluginServers...)

	embedded, err := ReconcileEmbeddedMCPServerID(next.EmbeddedServer, prev.EmbeddedServer)
	if err != nil {
		return MCPConfig{}, err
	}
	next.EmbeddedServer = embedded

	if err := ValidateMCPServerIDUniqueness(next); err != nil {
		return MCPConfig{}, err
	}
	return next, nil
}

// ValidateMCPServerIDUniqueness returns ErrMCPServerIDConflict when any two MCP resources share a non-empty ID.
func ValidateMCPServerIDUniqueness(cfg MCPConfig) error {
	seen := make(map[string]string, len(cfg.Servers)+len(cfg.PluginServers)+1)
	claim := func(id, label string) error {
		if id == "" {
			return nil
		}
		if other, ok := seen[id]; ok {
			return fmt.Errorf("%w: %s and %s share ID %q", ErrMCPServerIDConflict, other, label, id)
		}
		seen[id] = label
		return nil
	}
	for i := range cfg.Servers {
		label := fmt.Sprintf("remote server %q", cfg.Servers[i].Name)
		if err := claim(cfg.Servers[i].ID, label); err != nil {
			return err
		}
	}
	if err := claim(cfg.EmbeddedServer.ID, "embedded server"); err != nil {
		return err
	}
	for i := range cfg.PluginServers {
		label := fmt.Sprintf("plugin server %q", cfg.PluginServers[i].PluginID)
		if err := claim(cfg.PluginServers[i].ID, label); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileEmbeddedMCPServerID copies prev.ID onto an ID-less next (one
// embedded server, not a list heuristic). A non-empty next ID that differs
// from a non-empty prev ID is a conflict. Caller-chosen IDs on a previously
// ID-less embedded server are kept; both empty leaves next ID-less for the
// caller to mint.
func ReconcileEmbeddedMCPServerID(next, prev MCPEmbeddedServerConfig) (MCPEmbeddedServerConfig, error) {
	if next.ID == "" {
		next.ID = prev.ID
		return next, nil
	}
	if prev.ID != "" && next.ID != prev.ID {
		return MCPEmbeddedServerConfig{}, fmt.Errorf("%w: embedded server carries ID %q that differs from the stored ID %q", ErrMCPServerIDConflict, next.ID, prev.ID)
	}
	return next, nil
}

// PluginServerConfig describes an MCP server registered by another plugin.
type PluginServerConfig struct {
	// ID is the ABAC policy identity, keyed by PluginID so it survives re-registration
	// and Path changes. Runtime tool origin is PluginServerOrigin(PluginID).
	ID                  string            `json:"id,omitempty"`
	PluginID            string            `json:"plugin_id"`
	Name                string            `json:"name"`
	Path                string            `json:"path"`
	Enabled             bool              `json:"enabled"`
	ExposeExternal      bool              `json:"expose_external"`
	DefaultToolPolicies map[string]string `json:"default_tool_policies,omitempty"`
	ToolConfigs         []MCPToolConfig   `json:"tool_configs,omitempty"`
}
