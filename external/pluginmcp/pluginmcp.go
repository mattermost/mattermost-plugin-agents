// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// Package pluginmcp helps Mattermost plugins expose MCP tools to the Agents
// plugin. It handles tool-name namespacing, inter-plugin request checks, and
// async registration retries.
package pluginmcp

import (
	"context"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const agentsPluginID = "mattermost-ai"

// Default approval policy values a plugin may declare for its tools inside
// Mattermost Agents. Admin-saved policies always override these defaults,
// and unlicensed installations fall back to ToolPolicyAsk.
const (
	ToolPolicyAsk               = "ask"
	ToolPolicyAutoRunInDM       = "auto_run_in_dm"
	ToolPolicyAutoRunEverywhere = "auto_run_everywhere"
)

// Config is the wire descriptor sent to the Agents plugin on register.
// Version defaults to "0.0.1" when empty.
type Config struct {
	PluginID string `json:"plugin_id"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	// ExposeExternal, when true, allows the server's tools to appear on the
	// Agents plugin's external MCP aggregate (subject to Enabled and admin tool policy).
	ExposeExternal bool `json:"expose_external"`
	// DefaultToolPolicies maps tool names to their default approval policy for
	// internal Agents use (ToolPolicyAsk, ToolPolicyAutoRunInDM, or
	// ToolPolicyAutoRunEverywhere). Policies set via AddTool(..., WithDefaultPolicy(...))
	// are merged on top. Tools not listed default to ToolPolicyAsk. Avoid
	// ToolPolicyAutoRunEverywhere without good reason: it skips both call
	// approval and channel result-sharing checks.
	DefaultToolPolicies map[string]string `json:"default_tool_policies,omitempty"`
	Version             string            `json:"version,omitempty"`
	// Instructions are sent to MCP clients during the initialize handshake via
	// mcp.ServerOptions.Instructions so Agents can surface them to the LLM when
	// tools from this server load.
	Instructions string `json:"-"`
}

// PluginAPI is the minimal Mattermost plugin API subset pluginmcp needs.
type PluginAPI interface {
	PluginHTTP(*http.Request) *http.Response
}

// ReregisterHeader marks a POST from the Agents plugin to the server's Path
// asking the source plugin to register again, for example after the Agents
// plugin restarted. ServeHTTP answers with the same header set, which tells the
// Agents plugin that this library handled the request.
const ReregisterHeader = "X-Mattermost-Mcp-Reregister"

// Values of ReregisterHeader on the response.
const (
	ReregisterAccepted = "accepted"
	ReregisterStopped  = "stopped"
)

// retryPolicy controls the Register() backoff loop. Retries continue until
// registration succeeds, fails permanently, or Unregister is called; a warning
// is logged once after warnAfterAttempts failures. Tests override fields.
type retryPolicy struct {
	baseDelay         time.Duration
	maxDelay          time.Duration
	warnAfterAttempts int
}

var defaultRetryPolicy = retryPolicy{
	baseDelay:         1 * time.Second,
	maxDelay:          30 * time.Second,
	warnAfterAttempts: 15,
}

// Server is a cross-plugin MCP server owned by a source plugin. Safe for
// concurrent use after construction.
type Server struct {
	server    *mcp.Server
	config    Config
	pluginAPI PluginAPI

	// streamableHandler lazily builds the go-sdk HTTP handler on first request.
	streamableHandler func() http.Handler

	// Unregister calls regCancel to stop pending retries before firing its
	// own POST. regWG tracks the in-flight register goroutine so Unregister
	// can wait for it to drain before posting /unregister, avoiding a race
	// where a late /register lands after /unregister.
	regCtx    context.Context
	regCancel context.CancelFunc
	regWG     sync.WaitGroup

	// regMu guards registering and registerAgain, and orders regCancel
	// against starting a new register goroutine so regWG.Go never races
	// Unregister's regWG.Wait.
	regMu sync.Mutex
	// registering is true while the register goroutine runs.
	registering bool
	// registerAgain asks the running goroutine for one more registration
	// after the current one finishes, so a request that arrives just as a
	// registration completes is not lost.
	registerAgain bool
	// defaultToolPolicies holds per-tool defaults from Config and AddTool options.
	// Guarded by regMu.
	defaultToolPolicies map[string]string

	retry retryPolicy
}

// NewServer constructs a cross-plugin MCP server. The config must have
// non-empty PluginID, Name, and Path.
func NewServer(pluginAPI PluginAPI, config Config) *Server {
	regCtx, regCancel := context.WithCancel(context.Background())
	version := config.Version
	if version == "" {
		version = "0.0.1"
	}
	defaults := maps.Clone(config.DefaultToolPolicies)
	config.DefaultToolPolicies = nil
	var serverOpts *mcp.ServerOptions
	if config.Instructions != "" {
		serverOpts = &mcp.ServerOptions{Instructions: config.Instructions}
	}
	s := &Server{
		server: mcp.NewServer(
			&mcp.Implementation{
				Name:    config.PluginID,
				Version: version,
			},
			serverOpts,
		),
		config:              config,
		pluginAPI:           pluginAPI,
		regCtx:              regCtx,
		regCancel:           regCancel,
		defaultToolPolicies: defaults,
		retry:               defaultRetryPolicy,
	}
	s.streamableHandler = sync.OnceValue(s.buildStreamableHandler)
	return s
}

func (s *Server) setDefaultToolPolicy(toolName, policy string) {
	s.regMu.Lock()
	defer s.regMu.Unlock()
	if s.defaultToolPolicies == nil {
		s.defaultToolPolicies = make(map[string]string)
	}
	s.defaultToolPolicies[toolName] = policy
}

func (s *Server) registrationPayload() Config {
	s.regMu.Lock()
	defer s.regMu.Unlock()
	payload := s.config
	if len(s.defaultToolPolicies) > 0 {
		payload.DefaultToolPolicies = maps.Clone(s.defaultToolPolicies)
	} else {
		payload.DefaultToolPolicies = nil
	}
	return payload
}
