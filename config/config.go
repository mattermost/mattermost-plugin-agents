// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package config

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync/atomic"

	"github.com/mattermost/mattermost-plugin-agents/v2/embeddings"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

const (
	// DefaultChannelArtifactsMaxPerChannel and DefaultChannelArtifactVersionsToKeep
	// apply when the matching setting is unset; they mirror the channelartifacts
	// package defaults and the System Console placeholders.
	DefaultChannelArtifactsMaxPerChannel = 50
	DefaultChannelArtifactVersionsToKeep = 20

	tokenUsageLogToPluginEnvKey = "MM_FEATUREFLAGS_AI_TOKEN_USAGE_LOG_TO_PLUGIN" // #nosec G101 -- env var key name, not a credential
	tokenUsageLogToFileEnvKey   = "MM_FEATUREFLAGS_AI_TOKEN_USAGE_LOG_TO_FILE"   // #nosec G101 -- env var key name, not a credential
)

// Config is the plugin configuration. DefaultBotName and TranscriptGenerator
// are legacy username references, read only when the matching bot user ID
// field is empty.
type Config struct {
	Services                        []llm.ServiceConfig              `json:"services"`
	Bots                            []llm.BotConfig                  `json:"bots"`
	DefaultBotUserID                string                           `json:"defaultBotUserID"`
	TranscriptBotUserID             string                           `json:"transcriptBotUserID"`
	DefaultBotName                  string                           `json:"defaultBotName"`
	TranscriptGenerator             string                           `json:"transcriptBackend"`
	EnableTokenUsageLogging         bool                             `json:"enableTokenUsageLogging"`
	EnableCallSummary               bool                             `json:"enableCallSummary"`
	EnableTokenUsageLogToPlugin     *bool                            `json:"enableTokenUsageLogToPlugin,omitempty"`
	EnableTokenUsageLogToFile       *bool                            `json:"enableTokenUsageLogToFile,omitempty"`
	AllowedUpstreamHostnames        string                           `json:"allowedUpstreamHostnames"`
	AllowUnsafeLinks                bool                             `json:"allowUnsafeLinks"`
	AllowedLinkDomains              string                           `json:"allowedLinkDomains"`
	EnableHTMLArtifacts             bool                             `json:"enableHTMLArtifacts"`
	EnableChannelArtifacts          bool                             `json:"enableChannelArtifacts"`
	ChannelArtifactsMaxPerChannel   int                              `json:"channelArtifactsMaxPerChannel"`
	ChannelArtifactVersionsToKeep   int                              `json:"channelArtifactVersionsToKeep"`
	EnableChannelMentionToolCalling bool                             `json:"enableChannelMentionToolCalling"`
	EnableAmbientAutoReply          bool                             `json:"enableAmbientAutoReply"`
	EnableAgentAutoSetup            bool                             `json:"enableAgentAutoSetup"`
	EnableProjectChannels           bool                             `json:"enableProjectChannels"`
	ProjectDefaultServiceID         string                           `json:"projectDefaultServiceID"`
	ProjectDefaultModel             string                           `json:"projectDefaultModel"`
	ProjectAgentWebSearch           *bool                            `json:"projectAgentWebSearch,omitempty"`
	AllowNativeWebSearchInChannels  bool                             `json:"allowNativeWebSearchInChannels"`
	EmbeddingSearchConfig           embeddings.EmbeddingSearchConfig `json:"embeddingSearchConfig"`
	MCP                             MCPConfig                        `json:"mcp"`
	WebSearch                       WebSearchConfig                  `json:"webSearch"`
	TelemetryOutput                 string                           `json:"telemetryOutput"`
	OpenTelemetryEndpoint           string                           `json:"openTelemetryEndpoint"`
	// OpenTelemetryTLS dials the OTLP endpoint over TLS. Off by default so
	// configs saved before this field existed keep plaintext export.
	OpenTelemetryTLS bool `json:"openTelemetryTLS"`
	// OpenTelemetryHeaders holds OTLP export headers as comma-separated
	// key=value pairs (e.g. "Authorization=Basic ..."). It is a credential:
	// never log it or put it in spans or audit records.
	OpenTelemetryHeaders string `json:"openTelemetryHeaders"`
	// AgentVersionsToKeep is how many versions of each agent's history are
	// kept; older versions are deleted. 0 keeps every version.
	AgentVersionsToKeep int `json:"agentVersionsToKeep"`
	// SettingsAccess lists the users, besides system admins, who may view or
	// edit this configuration from the Agents product. Only system admins
	// change it, through its own route; saving the rest of the configuration
	// never does.
	SettingsAccess *SettingsAccess `json:"settingsAccess,omitempty"`
	// Dictation picks the transcription service for live dictation,
	// independently of any agent. The zero value means disabled.
	Dictation DictationConfig `json:"dictation"`
}

// DictationConfig configures live dictation in the message box.
type DictationConfig struct {
	Enabled bool `json:"enabled"`
	// ServiceID is an llm.ServiceConfig.ID, never a service name.
	ServiceID string `json:"serviceID"`
	// Model is an OpenAI model name, or an Azure deployment name.
	Model string `json:"model"`
	// Language is an optional ISO-639-1 hint, e.g. "en".
	Language string `json:"language,omitempty"`
	// UseChannelContext sends the channel name and people's names as hints.
	// Unset means on.
	UseChannelContext *bool `json:"useChannelContext,omitempty"`
}

// ChannelContextEnabled reports whether dictation sends channel context.
func (d DictationConfig) ChannelContextEnabled() bool {
	return d.UseChannelContext == nil || *d.UseChannelContext
}

type WebSearchConfig struct {
	Enabled        bool                   `json:"enabled"`
	Provider       string                 `json:"provider"`
	Brave          WebSearchBraveConfig   `json:"brave"`
	SearXNG        WebSearchSearXNGConfig `json:"searxng"`
	DomainDenylist []string               `json:"domainDenylist"`
}

type WebSearchSearXNGConfig struct {
	BaseURL     string `json:"baseURL"`
	ResultLimit int    `json:"resultLimit"`
}

type WebSearchBraveConfig struct {
	APIKey       string `json:"apiKey"`
	APIURL       string `json:"apiURL"`
	ResultLimit  int    `json:"resultLimit"`
	PollTimeout  int    `json:"pollTimeout"`
	PollInterval int    `json:"pollInterval"`
}

func (c *Config) Clone() *Config {
	clone, err := DeepCopyJSON(*c)
	if err != nil {
		panic(fmt.Sprintf("failed to clone configuration: %v", err))
	}

	return &clone
}

// GetServiceByID returns the service configuration for the given ID
func (c *Config) GetServiceByID(id string) (llm.ServiceConfig, bool) {
	for i := range c.Services {
		if c.Services[i].ID == id {
			return c.Services[i], true
		}
	}
	return llm.ServiceConfig{}, false
}

type UpdateListener func()

type Container struct {
	cfg       atomic.Pointer[Config]
	listeners []UpdateListener
}

// Config returns the whole configuration readonly. It never returns nil: before
// the first Update it returns a zero-value configuration.
// Avoid using this method, prefer using config though interfaces.
func (c *Container) Config() *Config {
	if cfg := c.cfg.Load(); cfg != nil {
		return cfg
	}
	return &Config{}
}

func (c *Container) GetTranscriptGenerator() string {
	return c.Config().TranscriptGenerator
}

func (c *Container) GetTranscriptBotUserID() string {
	return c.Config().TranscriptBotUserID
}

func (c *Container) GetBots() []llm.BotConfig {
	return c.Config().Bots
}

func (c *Container) GetDefaultBotName() string {
	return c.Config().DefaultBotName
}

func (c *Container) GetDefaultBotUserID() string {
	return c.Config().DefaultBotUserID
}

func (c *Container) EnableTokenUsageLogging() bool {
	return c.Config().EnableTokenUsageLogging
}

func (c *Container) EnableTokenUsageLogToPlugin() bool {
	if !c.Config().EnableTokenUsageLogging {
		return false
	}

	if enabled, ok := parseBooleanEnv(tokenUsageLogToPluginEnvKey); ok {
		return enabled
	}

	return false
}

func (c *Container) EnableTokenUsageLogToFile() bool {
	if !c.Config().EnableTokenUsageLogging {
		return false
	}

	if enabled, ok := parseBooleanEnv(tokenUsageLogToFileEnvKey); ok {
		return enabled
	}

	return true
}

func parseBooleanEnv(key string) (bool, bool) {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return false, false
	}

	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		return false, false
	}

	return parsed, true
}

func (c *Container) MCP() MCPConfig {
	return c.Config().MCP
}

func (c *Container) AllowUnsafeLinks() bool {
	return c.Config().AllowUnsafeLinks
}

func (c *Container) LinkPolicy() LinkPolicy {
	cfg := c.Config()
	return NewLinkPolicy(cfg.AllowUnsafeLinks, cfg.AllowedLinkDomains)
}

// EnableHTMLArtifacts reports whether agent-created HTML files are rendered
// as sandboxed interactive artifacts.
func (c *Container) EnableHTMLArtifacts() bool {
	return c.Config().EnableHTMLArtifacts
}

// EnableChannelArtifacts reports whether the channel artifact library is on.
// It requires EnableHTMLArtifacts, because the library only holds HTML artifacts.
func (c *Container) EnableChannelArtifacts() bool {
	cfg := c.Config()
	return cfg.EnableHTMLArtifacts && cfg.EnableChannelArtifacts
}

// ChannelArtifactsMaxPerChannel returns the per-channel artifact cap; 0 or less means the default.
func (c *Container) ChannelArtifactsMaxPerChannel() int {
	if n := c.Config().ChannelArtifactsMaxPerChannel; n > 0 {
		return n
	}
	return DefaultChannelArtifactsMaxPerChannel
}

// ChannelArtifactVersionsToKeep returns how many versions of one artifact the
// library keeps; 0 or less means the default.
func (c *Container) ChannelArtifactVersionsToKeep() int {
	if n := c.Config().ChannelArtifactVersionsToKeep; n > 0 {
		return n
	}
	return DefaultChannelArtifactVersionsToKeep
}

func (c *Container) EnableChannelMentionToolCalling() bool {
	return c.Config().EnableChannelMentionToolCalling
}

// EnableAmbientAutoReply reports whether the experimental ambient channel
// auto-reply modes may be configured and may fire.
func (c *Container) EnableAmbientAutoReply() bool {
	return c.Config().EnableAmbientAutoReply
}

// EnableAgentAutoSetup reports whether agent managers may start the
// experimental setup conversation, in which a regular agent changes its own
// name, instructions, and tools with them.
func (c *Container) EnableAgentAutoSetup() bool {
	return c.Config().EnableAgentAutoSetup
}

// EnableProjectChannels reports whether the experimental project channels are
// on: channels led by their own hidden agent.
func (c *Container) EnableProjectChannels() bool {
	return c.Config().EnableProjectChannels
}

// ProjectDefaultServiceID is the LLM service new project agents use.
func (c *Container) ProjectDefaultServiceID() string {
	return c.Config().ProjectDefaultServiceID
}

// ProjectDefaultModel is the model new project agents use; empty means the
// service's default model.
func (c *Container) ProjectDefaultModel() string {
	return c.Config().ProjectDefaultModel
}

// ProjectAgentWebSearch reports whether new project agents start with
// provider web search where their service and the license support it. Unset
// means on.
func (c *Container) ProjectAgentWebSearch() bool {
	enabled := c.Config().ProjectAgentWebSearch
	return enabled == nil || *enabled
}

func (c *Container) AllowNativeWebSearchInChannels() bool {
	return c.Config().AllowNativeWebSearchInChannels
}

// SettingsAccess returns the users delegated access to this configuration.
func (c *Container) SettingsAccess() SettingsAccess {
	if access := c.Config().SettingsAccess; access != nil {
		return *access
	}
	return SettingsAccess{}
}

func (c *Container) RegisterUpdateListener(listener UpdateListener) {
	c.listeners = append(c.listeners, listener)
}

func (c *Container) EmbeddingSearchConfig() embeddings.EmbeddingSearchConfig {
	return c.Config().EmbeddingSearchConfig
}

// GetServices returns a shallow copy of the configured services so callers can
// hold and iterate a stable snapshot while the container is updated.
func (c *Container) GetServices() []llm.ServiceConfig {
	cfg := c.cfg.Load()
	if cfg == nil {
		return nil
	}
	return slices.Clone(cfg.Services)
}

// GetServiceByID returns the service configuration for the given ID
func (c *Container) GetServiceByID(id string) (llm.ServiceConfig, bool) {
	return c.Config().GetServiceByID(id)
}

// Update replaces the current configuration and notifies all listeners.
// The new configuration is deep-copied to ensure the new and old
// configurations are independent of each other.
func (c *Container) Update(newConfig *Config) {
	clone, err := cloneConfig(newConfig)
	if err != nil {
		panic(err)
	}
	c.cfg.Store(clone)

	for _, listener := range c.listeners {
		listener()
	}
}

// StorePersistedConfigWithoutNotify updates in-memory configuration from a value read back from
// persistent storage without notifying update listeners. Use when the current call stack may
// already be servicing a listener (for example after SaveConfig during legacy migration) to
// avoid re-entrant listener invocation and deadlocks.
func (c *Container) StorePersistedConfigWithoutNotify(newConfig *Config) error {
	clone, err := cloneConfig(newConfig)
	if err != nil {
		return err
	}
	c.cfg.Store(clone)
	return nil
}

// cloneConfig deep-copies cfg so the stored configuration is independent of
// the caller's value. A nil cfg becomes a zero-value configuration, so the
// container never holds a nil pointer.
func cloneConfig(cfg *Config) (*Config, error) {
	if cfg == nil {
		return &Config{}, nil
	}
	clone, err := DeepCopyJSON(*cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to deep copy configuration: %w", err)
	}
	return &clone, nil
}

// DeepCopyJSON creates a deep copy of JSON-serializable structs
func DeepCopyJSON[T any](src T) (T, error) {
	var dst T
	data, err := json.Marshal(src)
	if err != nil {
		return dst, err
	}
	err = json.Unmarshal(data, &dst)
	return dst, err
}
