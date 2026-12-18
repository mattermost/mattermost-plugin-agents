// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/logger"
	"github.com/mattermost/mattermost-plugin-agents/v2/search"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCPToolContext provides MCP-specific functionality with the authenticated client.
type MCPToolContext struct {
	Ctx        context.Context
	Client     *model.Client4
	AccessMode AccessMode
	BotUserID  string // User ID for AI-generated content tracking: Bot ID (embedded) or authenticated user ID (external servers)

	// UserID is the Mattermost user ID of the user the Client is authenticated as.
	// Empty when the auth provider cannot resolve an authenticated user.
	UserID string

	sourceMu          sync.Mutex
	sourceChannels    []*model.Channel
	sourceChannelsSet bool
}

// sourceChannelsMetaKey is the MCP CallToolResult.Meta key listing the
// Mattermost channels a tool result drew from.
const sourceChannelsMetaKey = "source_channels"

// recordSourceChannels notes the Mattermost channels a tool result drew from.
// An empty call still marks provenance as determined (no channel sources).
func (c *MCPToolContext) recordSourceChannels(channels ...*model.Channel) {
	if c == nil {
		return
	}
	c.sourceMu.Lock()
	defer c.sourceMu.Unlock()
	c.sourceChannelsSet = true
	for _, ch := range channels {
		if ch == nil {
			continue
		}
		already := false
		for _, existing := range c.sourceChannels {
			if existing != nil && existing.Id != "" && existing.Id == ch.Id {
				already = true
				break
			}
		}
		if !already {
			c.sourceChannels = append(c.sourceChannels, ch)
		}
	}
}

// recordChannelByID records the channel a read looked at. A failed lookup
// still records the id so provenance is determined but not treated as readable.
func recordChannelByID(mcpContext *MCPToolContext, channelID string) {
	if mcpContext == nil {
		return
	}
	if channelID == "" || mcpContext.Client == nil {
		mcpContext.recordSourceChannels(&model.Channel{Id: channelID})
		return
	}
	channel, _, err := mcpContext.Client.GetChannel(mcpContext.Ctx, channelID)
	if err != nil || channel == nil {
		mcpContext.recordSourceChannels(&model.Channel{Id: channelID})
		return
	}
	mcpContext.recordSourceChannels(channel)
}

// recordFileChannels records the channels that own the given files.
func recordFileChannels(mcpContext *MCPToolContext, infos []*model.FileInfo) {
	if mcpContext == nil {
		return
	}
	if len(infos) == 0 {
		mcpContext.recordSourceChannels()
		return
	}
	var channels []*model.Channel
	for _, info := range infos {
		if info == nil || info.ChannelId == "" {
			// Record an empty-ID placeholder so files without a known channel
			// fail closed rather than looking like a channel-free result.
			channels = append(channels, &model.Channel{})
			continue
		}
		if mcpContext.Client == nil {
			channels = append(channels, &model.Channel{Id: info.ChannelId})
			continue
		}
		channel, _, err := mcpContext.Client.GetChannel(mcpContext.Ctx, info.ChannelId)
		if err != nil || channel == nil {
			channels = append(channels, &model.Channel{Id: info.ChannelId})
			continue
		}
		channels = append(channels, channel)
	}
	mcpContext.recordSourceChannels(channels...)
}

func sourceChannelsMeta(channels []*model.Channel) mcp.Meta {
	encoded := make([]any, 0, len(channels))
	for _, ch := range channels {
		if ch == nil {
			continue
		}
		encoded = append(encoded, map[string]any{
			"id":           ch.Id,
			"type":         string(ch.Type),
			"team_id":      ch.TeamId,
			"name":         ch.Name,
			"display_name": ch.DisplayName,
		})
	}
	return mcp.Meta{sourceChannelsMetaKey: encoded}
}

// MCPToolResolver defines the signature for MCP tool resolvers
type MCPToolResolver func(*MCPToolContext, llm.ToolArgumentGetter) (string, error)

// typed adapts a resolver that accepts an already-decoded argument struct into
// an MCPToolResolver. It owns argument decoding and the standard "invalid
// arguments" error, so individual resolvers start at their real logic.
func typed[T any](name string, fn func(*MCPToolContext, T) (string, error)) MCPToolResolver {
	return func(mcpContext *MCPToolContext, argsGetter llm.ToolArgumentGetter) (string, error) {
		var args T
		if err := argsGetter(&args); err != nil {
			return "", fmt.Errorf("failed to get arguments for tool %s: %w", name, err)
		}
		return fn(mcpContext, args)
	}
}

// mcpTool builds an MCPTool from a name, description, and typed resolver. The
// input schema is derived from the resolver's argument type and the provider's
// access mode, and the name is wired into the resolver once, so registration
// sites state each fact a single time.
func mcpTool[T any](p *MattermostToolProvider, name, description string, handler func(*MCPToolContext, T) (string, error)) MCPTool {
	return MCPTool{
		Name:        name,
		Description: description,
		Schema:      NewJSONSchemaForAccessMode[T](string(p.accessMode)),
		Resolver:    typed(name, handler),
	}
}

// mcpReadTool is mcpTool with ReadOnly set, for tools that only retrieve data.
func mcpReadTool[T any](p *MattermostToolProvider, name, description string, handler func(*MCPToolContext, T) (string, error)) MCPTool {
	tool := mcpTool(p, name, description, handler)
	tool.ReadOnly = true
	return tool
}

// MCPTool represents a tool specifically for MCP use with our custom context
type MCPTool struct {
	Name        string
	Description string
	Schema      *jsonschema.Schema
	Resolver    MCPToolResolver

	// ReadOnly is true when the tool only retrieves data. State-changing tools
	// are available at Enterprise and above.
	ReadOnly bool

	// ScopedUnsupported is true for a read-only tool that cannot work under a
	// scoped session; see scopedUnsupportedTools.
	ScopedUnsupported bool
}

type ToolProvider interface {
	ProvideTools(*mcp.Server)
}

// ServerConfig defines the common configuration methods every MCP server type
// provides to the tool provider.
type ServerConfig interface {
	GetMMServerURL() string
	GetMMInternalServerURL() string
	GetDevMode() bool
	GetTrackAIGenerated() bool
}

// SemanticSearchService provides semantic search capabilities for the MCP server.
// *search.Search implements this interface directly for embedded servers.
// HTTPSemanticSearchService implements it for external servers via HTTP callbacks.
type SemanticSearchService interface {
	Enabled() bool
	Search(ctx context.Context, query string, opts search.Options) ([]search.RAGResult, error)
}

// MattermostToolProvider provides Mattermost tools following the mmtools pattern
type MattermostToolProvider struct {
	authProvider            auth.AuthenticationProvider
	logger                  logger.Logger
	mmServerURL             string // Mattermost server URL for API communication (internal URL if set, otherwise external)
	devMode                 bool
	accessMode              AccessMode
	trackAIGenerated        bool                  // Whether to add ai_generated_by props to posts
	searchService           SemanticSearchService // Optional semantic search service, can be nil
	fileContentService      FileContentService    // Optional file content service for read_file, can be nil
	pluginBackends          PluginBackends        // Optional in-process plugin domain backends (agents, auto-reply, conversations, skills)
	allowStateChangingTools func() bool           // Evaluated per request; nil fails closed
}

// NewMattermostToolProvider creates a new tool provider.
// searchService and fileContentService are optional and can be nil when the
// corresponding capability is unavailable. Pass a zero PluginBackends value
// when plugin-backed tools should be omitted from the catalog (except legacy
// list_agents).
// allowStateChangingTools is a runtime predicate evaluated on each tools/list
// and tools/call; a nil predicate means state-changing tools are not available.
func NewMattermostToolProvider(authProvider auth.AuthenticationProvider, logger logger.Logger, config ServerConfig, accessMode AccessMode, searchService SemanticSearchService, fileContentService FileContentService, allowStateChangingTools func() bool, pluginBackends PluginBackends) *MattermostToolProvider {
	// Use internal URL for API communication if provided, otherwise fallback to external URL
	serverURL := config.GetMMInternalServerURL()
	if serverURL == "" {
		serverURL = config.GetMMServerURL()
	}

	return &MattermostToolProvider{
		authProvider:            authProvider,
		logger:                  logger,
		mmServerURL:             serverURL,
		devMode:                 config.GetDevMode(),
		accessMode:              accessMode,
		trackAIGenerated:        config.GetTrackAIGenerated(),
		searchService:           searchService,
		fileContentService:      fileContentService,
		pluginBackends:          pluginBackends,
		allowStateChangingTools: allowStateChangingTools,
	}
}

func (p *MattermostToolProvider) mcpTools() []MCPTool {
	// Tool groups in registration order.
	groups := []func() []MCPTool{
		p.getPostTools,
		p.getScheduledPostTools,
		p.getDraftTools,
		p.getReactionTools,
		p.getThreadTools,
		p.getChannelTools,
		p.getChannelMemberTools,
		p.getSidebarTools,
		p.getBookmarkTools,
		p.getUserTools,
		p.getStatusTools,
		p.getTeamTools,
		p.getSearchTools,
		p.getFileTools,
		p.getIntegrationTools,
		p.getGroupTools,
		p.getRoleTools,
		p.getAgentTools,
		p.getAutoReplyTools,
		p.getConversationTools,
		p.getSkillTools,
	}

	// Dev tools are only exposed when dev mode is enabled.
	if p.devMode {
		groups = append(groups, p.getDevUserTools, p.getDevPostTools)
	}

	var mcpTools []MCPTool
	for _, group := range groups {
		mcpTools = append(mcpTools, group()...)
	}
	for i := range mcpTools {
		_, mcpTools[i].ScopedUnsupported = scopedUnsupportedTools[mcpTools[i].Name]
	}
	return mcpTools
}

// ToolNames returns the names of the tools this provider will register.
func (p *MattermostToolProvider) ToolNames() []string {
	mcpTools := p.mcpTools()
	names := make([]string, 0, len(mcpTools))
	for _, mcpTool := range mcpTools {
		names = append(names, mcpTool.Name)
	}
	return names
}

// ProvideTools registers all available MCP tools with the server.
func (p *MattermostToolProvider) ProvideTools(mcpServer *mcp.Server) {
	stateChanging := map[string]struct{}{}
	for _, mcpTool := range p.mcpTools() {
		p.registerDynamicTool(mcpServer, mcpTool)
		if !mcpTool.ReadOnly {
			stateChanging[mcpTool.Name] = struct{}{}
		}
	}

	// State-changing tools are listed and callable when allowStateChangingTools
	// reports they are available (Enterprise and above).
	mcpServer.AddReceivingMiddleware(stateChangingToolsMiddleware(stateChanging, p.allowStateChangingTools))
}

// stateChangingAllowed reports whether state-changing tools are available.
// A nil predicate fails closed.
func stateChangingAllowed(allow func() bool) bool {
	return allow != nil && allow()
}

// stateChangingToolsUnavailableMessage is the tools/call error text when
// state-changing Mattermost tools are not available at the current license level.
func stateChangingToolsUnavailableMessage() string {
	return enterprise.DisplayName(enterprise.CapStateChangingTools) + " are available at Enterprise and above"
}

func stateChangingToolsLicenseResult() *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: stateChangingToolsUnavailableMessage()},
		},
		IsError: true,
	}
}

func mcpCallToolName(req mcp.Request) string {
	if req == nil {
		return ""
	}
	params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
	if !ok || params == nil {
		return ""
	}
	return params.Name
}

// stateChangingToolsMiddleware returns MCP receiving middleware that omits
// state-changing tools from tools/list when they are not available at the
// current license level, and answers a tools/call of such a tool with an MCP
// tool error result. allowStateChangingTools is evaluated per request so a
// license change is visible without rebuilding the server.
func stateChangingToolsMiddleware(stateChanging map[string]struct{}, allowStateChangingTools func() bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				name := mcpCallToolName(req)
				if _, gated := stateChanging[name]; gated && !stateChangingAllowed(allowStateChangingTools) {
					return stateChangingToolsLicenseResult(), nil
				}
				return next(ctx, method, req)
			}

			result, err := next(ctx, method, req)
			if err != nil || method != "tools/list" || stateChangingAllowed(allowStateChangingTools) {
				return result, err
			}
			listResult, ok := result.(*mcp.ListToolsResult)
			if !ok {
				return result, nil
			}

			filtered := make([]*mcp.Tool, 0, len(listResult.Tools))
			for _, tool := range listResult.Tools {
				if _, gated := stateChanging[tool.Name]; gated {
					continue
				}
				filtered = append(filtered, tool)
			}
			listResult.Tools = filtered
			return listResult, nil
		}
	}
}

// registerDynamicTool registers a single tool with the MCP server.
func (p *MattermostToolProvider) registerDynamicTool(server *mcp.Server, mcpTool MCPTool) {
	tool := &mcp.Tool{
		Name:        mcpTool.Name,
		Description: mcpTool.Description,
		InputSchema: nil, // Initialize as nil, will be set below if schema is available
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint: mcpTool.ReadOnly,
		},
	}
	if mcpTool.ScopedUnsupported {
		tool.Meta = mcp.Meta{llm.ScopedUnsupportedMetaKey: true}
	}

	// Set the InputSchema from the MCPTool schema
	if mcpTool.Schema != nil {
		tool.InputSchema = mcpTool.Schema
		p.logger.Debug("Registered tool with schema", "tool", mcpTool.Name)
	} else {
		// The MCP SDK requires an input schema, so provide a basic empty object schema
		// This maintains compatibility with tools that don't define schemas
		emptySchema := &jsonschema.Schema{
			Type:       "object",
			Properties: make(map[string]*jsonschema.Schema),
		}
		tool.InputSchema = emptySchema
		p.logger.Debug("Registered tool with empty schema (no schema provided)", "tool", mcpTool.Name)
	}

	handler := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		// Log tool invocation
		p.logger.Debug("MCP tool called", "tool", mcpTool.Name)

		// Defense in depth: scoped sessions only permit scoped-compatible read tools,
		// even if a caller invokes tools/call directly without going through tools/list filtering.
		if runsScoped(ctx) && (!mcpTool.ReadOnly || mcpTool.ScopedUnsupported) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: scopedOutOfScopeMessage},
				},
				IsError: true,
			}, nil
		}

		// Create MCP context from the authenticated client, passing along any metadata
		mcpContext, err := p.createMCPToolContext(ctx, req.Params.Meta)
		if err != nil {
			p.logger.Debug("Failed to create MCP tool context", "error", err)
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: "Error: " + err.Error()},
				},
				IsError: true,
			}, nil
		}

		// Create argument getter that extracts arguments from the MCP request
		argsGetter := func(target any) error {
			// Convert MCP arguments to the target struct
			argumentsBytes, marshalErr := json.Marshal(req.Params.Arguments)
			if marshalErr != nil {
				return fmt.Errorf("failed to marshal arguments: %w", marshalErr)
			}

			// Validate access restrictions before unmarshaling
			if validationErr := validateAccessRestrictions(argumentsBytes, target, string(mcpContext.AccessMode)); validationErr != nil {
				return fmt.Errorf("access validation failed: %w", validationErr)
			}

			return json.Unmarshal(argumentsBytes, target)
		}

		// Call the tool resolver
		result, err := mcpTool.Resolver(mcpContext, argsGetter)
		if err != nil {
			p.logger.Debug("MCP tool failed", "tool", mcpTool.Name, "error", err.Error())
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: toolErrorText(err)},
				},
				IsError: true,
			}, nil
		}

		// Log successful completion
		p.logger.Debug("MCP tool completed successfully", "tool", mcpTool.Name)

		// Return successful result
		callToolResult := &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: result},
			},
			IsError: false,
		}
		if mcpContext.sourceChannelsSet {
			callToolResult.Meta = sourceChannelsMeta(mcpContext.sourceChannels)
		}
		return callToolResult, nil
	}

	// Register the tool using the Server.AddTool method
	server.AddTool(tool, handler)
}

// scopedOutOfScopeErrorID is the Mattermost error ID of a request a scoped
// session may not make. The server answers the same way for something that
// does not exist and for something outside the scope, so the model is told
// both.
const scopedOutOfScopeErrorID = "api.context.scoped_session_out_of_scope"

// scopedOutOfScopeMessage is what a scoped agent's model sees for such a
// failure, in place of the server's internal error.
const scopedOutOfScopeMessage = "Error: not found, or not accessible in this agent's scope"

func toolErrorText(err error) string {
	if isOutOfScopeError(err) {
		return scopedOutOfScopeMessage
	}
	return "Error: " + err.Error()
}

// isOutOfScopeError reports whether err is the server's answer to a request a
// scoped session may not make, which is also its answer to one for something
// that does not exist.
func isOutOfScopeError(err error) bool {
	var appErr *model.AppError
	return (errors.As(err, &appErr) && strings.HasPrefix(appErr.Id, scopedOutOfScopeErrorID)) || strings.Contains(err.Error(), scopedOutOfScopeErrorID)
}

// authenticatedClientAndUserID returns the authenticated client and, when the
// provider can tell, the user's ID. Providers that validate both at once are
// asked once so a tool call costs a single session validation.
func (p *MattermostToolProvider) authenticatedClientAndUserID(ctx context.Context) (*model.Client4, string, error) {
	if both, ok := p.authProvider.(auth.ClientAndUserProvider); ok {
		client, user, err := both.GetAuthenticatedClientAndUser(ctx)
		if err != nil {
			return nil, "", err
		}
		if user == nil {
			return client, "", nil
		}
		return client, user.Id, nil
	}

	client, err := p.authProvider.GetAuthenticatedMattermostClient(ctx)
	if err != nil {
		return nil, "", err
	}
	var userID string
	if identityProvider, ok := p.authProvider.(auth.UserIdentityProvider); ok {
		if user, userErr := identityProvider.GetAuthenticatedUser(ctx); userErr == nil && user != nil {
			userID = user.Id
		} else if userErr != nil {
			p.logger.Debug("failed to resolve authenticated user for tool-call context", "error", userErr.Error())
		}
	}
	return client, userID, nil
}

// createMCPToolContext creates an MCPToolContext from the Go context, authenticated client, and request metadata
func (p *MattermostToolProvider) createMCPToolContext(ctx context.Context, metadata mcp.Meta) (*MCPToolContext, error) {
	client, userID, err := p.authenticatedClientAndUserID(ctx)
	if err != nil {
		return nil, err
	}

	mcpContext := &MCPToolContext{
		Ctx:        ctx,
		Client:     client,
		AccessMode: p.accessMode,
		UserID:     userID,
	}

	// Extract bot_user_id from metadata if present (for embedded servers)
	// Only do this when tracking is enabled
	if p.trackAIGenerated && metadata != nil {
		if botUserID, ok := metadata["bot_user_id"].(string); ok {
			mcpContext.BotUserID = botUserID
		}
	}

	return mcpContext, nil
}

// NewJSONSchemaForAccessMode creates a JSONSchema from a Go struct, filtering fields based on access mode
//
// Access tag examples:
//   - access:"local" - only available for local access mode
//   - access:"remote" - only available for remote access mode
//   - access:"local,remote" - available for both local and remote access modes
//   - no access tag - available in all access modes
//
// The function uses comma-separated parsing, so you can specify multiple access modes.
func NewJSONSchemaForAccessMode[T any](accessMode string) *jsonschema.Schema {
	// Validate access mode - empty string indicates uninitialized AccessMode
	if accessMode == "" {
		panic("access mode cannot be empty - indicates uninitialized AccessMode")
	}

	// Get the base schema
	baseSchema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Sprintf("failed to create JSON schema from struct: %v", err))
	}

	// Identify the properties the current access mode is not allowed to set.
	excluded := excludedFieldsForAccessMode(reflect.TypeFor[T](), accessMode)
	if len(excluded) == 0 {
		return baseSchema
	}

	// Shallow-copy the base schema and drop only the excluded properties, so that
	// everything else the generator produced ($defs, AdditionalProperties, item
	// schemas, ...) is preserved.
	filtered := *baseSchema
	filtered.Properties = make(map[string]*jsonschema.Schema, len(baseSchema.Properties))
	for name, prop := range baseSchema.Properties {
		if !excluded[name] {
			filtered.Properties[name] = prop
		}
	}
	if len(baseSchema.Required) > 0 {
		required := make([]string, 0, len(baseSchema.Required))
		for _, name := range baseSchema.Required {
			if !excluded[name] {
				required = append(required, name)
			}
		}
		filtered.Required = required
	}
	return &filtered
}

// excludedFieldsForAccessMode returns the set of JSON field names on struct type
// t that the given access mode is not allowed to use, per each field's `access:`
// tag. Returns nil when nothing is restricted.
func excludedFieldsForAccessMode(t reflect.Type, accessMode string) map[string]bool {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}

	var excluded map[string]bool
	for field := range t.Fields() {
		name := jsonFieldName(field)
		if name == "" {
			continue
		}
		restrictionTag := field.Tag.Get("access")
		if restrictionTag != "" && !isAccessAllowed(restrictionTag, accessMode) {
			if excluded == nil {
				excluded = make(map[string]bool)
			}
			excluded[name] = true
		}
	}
	return excluded
}

// jsonFieldName returns the JSON object key for a struct field, or "" when the
// field has no usable json tag (omitted or "-").
func jsonFieldName(field reflect.StructField) string {
	jsonTag := field.Tag.Get("json")
	if jsonTag == "" || jsonTag == "-" {
		return ""
	}
	return strings.Split(jsonTag, ",")[0]
}

// isAccessAllowed checks if the current access mode is allowed based on the access tag
// Supports comma-separated access modes (e.g., "local", "remote", "local,remote")
func isAccessAllowed(restrictionTag, currentAccessMode string) bool {
	if restrictionTag == "" {
		return true // No restrictions
	}

	return slices.Contains(strings.Split(strings.ReplaceAll(restrictionTag, " ", ""), ","), currentAccessMode)
}

// validateAccessRestrictions validates that no access-restricted fields are present in the JSON data
// for the current access mode. This prevents clients from sending fields they shouldn't have access to.
func validateAccessRestrictions(jsonData []byte, target any, currentAccessMode string) error {
	if currentAccessMode == "" {
		panic("access mode cannot be empty - indicates uninitialized AccessMode")
	}
	// Get the struct type to inspect field tags
	targetType := reflect.TypeOf(target)
	if targetType.Kind() == reflect.Pointer {
		targetType = targetType.Elem()
	}

	// If it's not a struct, no validation needed
	if targetType.Kind() != reflect.Struct {
		return nil
	}

	// Check if the incoming JSON is actually an object/map
	// If it's not an object, we can't have field restrictions to validate
	var incomingData map[string]any
	if err := json.Unmarshal(jsonData, &incomingData); err != nil {
		// If JSON can't be parsed as an object, it's likely a primitive value or array
		// In this case, there are no fields to validate transport restrictions for
		return nil
	}

	// Check each field in the struct
	for field := range targetType.Fields() {
		name := jsonFieldName(field)
		if name == "" {
			continue
		}

		// Check if this field is present in the incoming data
		if _, fieldPresent := incomingData[name]; !fieldPresent {
			continue // Field not provided, so no validation needed
		}

		// Check access tag
		restrictionTag := field.Tag.Get("access")

		// If field has access restrictions and current access mode is not allowed
		if restrictionTag != "" && !isAccessAllowed(restrictionTag, currentAccessMode) {
			return fmt.Errorf("field '%s' is not available in %s access mode (requires: %s)", name, currentAccessMode, restrictionTag)
		}
	}

	return nil
}
