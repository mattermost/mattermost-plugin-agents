// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/google/jsonschema-go/jsonschema"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
)

// Tool represents a function that can be called by the language model during a conversation.
//
// Each tool has a name, description, and schema that defines its parameters. These are passed to the LLM for it to understand what capabilities it has.
// It is the Resolver function that implements the actual functionality.
//
// The Schema field should contain a JSONSchema that defines the expected structure of the tool's arguments.
// The Resolver function receives the request context, conversation context, and parsed arguments,
// and returns either a result that will be passed to the LLM or an error.
type Tool struct {
	Name        string
	Description string
	Schema      any
	Resolver    ToolResolver

	// Title is an optional human-readable display name resolved from MCP
	// metadata (title > annotations.title) and Unicode-sanitized at capture
	// (mcp.UserClients.GetTools). Empty for built-in tools and MCP tools that
	// do not declare one.
	Title string

	// ServerOrigin identifies the MCP server this tool came from (the BaseURL).
	// Empty for built-in (non-MCP) tools. Used for auto-approval decisions.
	ServerOrigin string

	// ReadOnly marks an embedded Mattermost MCP tool that only retrieves data.
	// It is only set for the embedded server, whose annotations the plugin
	// controls; other servers' read-only hints are not trusted.
	ReadOnly bool

	// ScopedUnsupported marks an embedded Mattermost MCP tool that cannot work
	// under a scoped session, because the REST routes it needs are outside any
	// read-only scope. Like ReadOnly, it is only set for the embedded server.
	ScopedUnsupported bool

	// ReadOnlyHint is the MCP server's annotations.readOnlyHint metadata.
	// Used only for UI grouping/hints; never for approval or authorization.
	ReadOnlyHint bool

	// UserInteraction marks a tool whose pending call is answered by the
	// requesting user in the Mattermost UI instead of executed by the server;
	// the Resolver is only an error backstop. Empty for normal tools.
	UserInteraction string

	// ValidateArguments optionally rejects the model's raw arguments before
	// the call is approved, executed, or shown to the user. An error fails the
	// call with that message so the model can retry. Needed for tools whose
	// arguments are not consumed until after a user round trip.
	ValidateArguments func(json.RawMessage) error

	// AutoExecute marks a built-in tool that runs without user approval, like
	// the MCP dynamic-loading meta-tools. Reserve it for tools whose side
	// effect is scoped to this assistant's own response or conversation
	// control flow (e.g. CreateFile attaching a file, wait_for_async_work
	// scheduling a later resume). Only honored for tools with an empty
	// ServerOrigin — MCP tools must never auto-execute through this flag.
	AutoExecute bool

	// ScopedOptIn marks a built-in tool that a scoped channel turn, which runs
	// every tool without asking, offers only when the agent's allowlist names
	// it under BuiltinToolsOrigin.
	ScopedOptIn bool
}

// UserInteractionSelect identifies tools answered by the user picking from a
// set of options presented in the Mattermost UI.
const UserInteractionSelect = "select"

// UserInteractionConnect identifies tools answered by the user connecting
// their account to an MCP server from the Mattermost UI.
const UserInteractionConnect = "connect"

type ToolResolver func(ctx context.Context, llmCtx *Context, argsGetter ToolArgumentGetter) (string, error)

// WithBoundParams creates a new Tool with parameters bound to fixed values.
// Bound parameters are:
// - Removed from the schema (LLM cannot see or manipulate them)
// - Automatically injected when arguments are validated and when the resolver is called
func (t Tool) WithBoundParams(params map[string]any) Tool {
	cloned := t
	cloned.Schema = removeSchemaProperties(t.Schema, params)
	cloned.Resolver = wrapResolverWithBoundParams(t.Resolver, params)
	cloned.ValidateArguments = wrapValidateArgumentsWithBoundParams(t.ValidateArguments, params)
	return cloned
}

func wrapValidateArgumentsWithBoundParams(original func(json.RawMessage) error, params map[string]any) func(json.RawMessage) error {
	if original == nil || len(params) == 0 {
		return original
	}

	return func(input json.RawMessage) error {
		trimmed := strings.TrimSpace(string(input))
		raw := []byte(trimmed)
		if len(raw) == 0 {
			raw = []byte("{}")
		}
		if err := rejectDuplicateJSONKeys(raw); err != nil {
			return err
		}

		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
			return original(input)
		}
		maps.Copy(obj, params)
		merged, err := json.Marshal(obj)
		if err != nil {
			return fmt.Errorf("marshal bound arguments: %w", err)
		}
		return original(merged)
	}
}

// removeSchemaProperties removes the specified properties from a JSON schema.
// It returns a modified copy of the schema, leaving the original unchanged.
func removeSchemaProperties(schema any, params map[string]any) any {
	if schema == nil || len(params) == 0 {
		return schema
	}

	// Type assert to *jsonschema.Schema
	jsonSchema, ok := schema.(*jsonschema.Schema)
	if !ok {
		// If not a jsonschema.Schema, return as-is
		return schema
	}

	// Create a shallow copy of the schema
	newSchema := *jsonSchema

	// Copy and filter properties
	if jsonSchema.Properties != nil {
		newSchema.Properties = make(map[string]*jsonschema.Schema)
		for name, prop := range jsonSchema.Properties {
			if _, isBound := params[name]; !isBound {
				newSchema.Properties[name] = prop
			}
		}
	}

	// Copy and filter required array
	if len(jsonSchema.Required) > 0 {
		newSchema.Required = make([]string, 0, len(jsonSchema.Required))
		for _, name := range jsonSchema.Required {
			if _, isBound := params[name]; !isBound {
				newSchema.Required = append(newSchema.Required, name)
			}
		}
	}

	return &newSchema
}

// wrapResolverWithBoundParams creates a wrapped resolver that injects bound parameters
func wrapResolverWithBoundParams(original ToolResolver, params map[string]any) ToolResolver {
	if original == nil || len(params) == 0 {
		return original
	}

	return func(ctx context.Context, llmCtx *Context, argsGetter ToolArgumentGetter) (string, error) {
		wrappedGetter := func(args any) error {
			// First unmarshal the original args
			if err := argsGetter(args); err != nil {
				return err
			}
			// Then inject bound params
			return injectBoundParams(args, params)
		}
		return original(ctx, llmCtx, wrappedGetter)
	}
}

// injectBoundParams injects bound parameter values into the args struct or map
func injectBoundParams(args any, params map[string]any) error {
	if len(params) == 0 {
		return nil
	}

	val := reflect.ValueOf(args)
	if val.Kind() != reflect.Pointer || val.IsNil() {
		return fmt.Errorf("args must be a non-nil pointer, got %T", args)
	}

	elem := val.Elem()

	// Handle map[string]interface{} or similar maps
	if elem.Kind() == reflect.Map {
		if elem.IsNil() {
			elem.Set(reflect.MakeMap(elem.Type()))
		}
		for k, v := range params {
			elem.SetMapIndex(reflect.ValueOf(k), reflect.ValueOf(v))
		}
		return nil
	}

	// Handle Struct
	if elem.Kind() == reflect.Struct {
		for k, v := range params {
			field := findFieldByNameOrTag(elem, k)
			if field.IsValid() && field.CanSet() {
				valToSet := reflect.ValueOf(v)
				if valToSet.Type().ConvertibleTo(field.Type()) {
					field.Set(valToSet.Convert(field.Type()))
				} else if valToSet.Kind() == reflect.Float64 {
					// Handle JSON number to int conversion
					switch field.Kind() {
					case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
						field.SetInt(int64(valToSet.Float()))
					case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
						field.SetUint(uint64(valToSet.Float()))
					}
				}
			}
		}
		return nil
	}

	return nil
}

// findFieldByNameOrTag finds a struct field by name or json tag
func findFieldByNameOrTag(val reflect.Value, name string) reflect.Value {
	typ := val.Type()

	// First try exact match on field name
	if f := val.FieldByName(name); f.IsValid() {
		return f
	}

	// Try json tag
	for i := 0; i < val.NumField(); i++ {
		field := typ.Field(i)
		tag := field.Tag.Get("json")
		if tag == "" {
			continue
		}
		// Handle "name,omitempty"
		parts := strings.Split(tag, ",")
		if parts[0] == name {
			return val.Field(i)
		}
	}
	return reflect.Value{}
}

// ToolCallStatus represents the current status of a tool call
type ToolCallStatus int

const (
	// ToolCallStatusPending indicates the tool is waiting for user approval/rejection
	ToolCallStatusPending ToolCallStatus = iota
	// ToolCallStatusAccepted indicates the user has accepted the tool call but it's not resolved yet
	ToolCallStatusAccepted
	// ToolCallStatusRejected indicates the user has rejected the tool call
	ToolCallStatusRejected
	// ToolCallStatusError indicates the tool call was accepted but errored during resolution
	ToolCallStatusError
	// ToolCallStatusSuccess indicates the tool call was accepted and resolved successfully
	ToolCallStatusSuccess
	// ToolCallStatusAutoApproved indicates the tool call was auto-approved and executed
	// by the MCP approved servers feature per admin configuration.
	// This status is set by the stream wrapper and consumed by the streaming layer
	// to skip the call-approval UI and proceed directly to result-sharing.
	ToolCallStatusAutoApproved
)

// ToolCall represents a tool call. An empty result indicates that the tool has not yet been resolved.
type ToolCall struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Arguments   json.RawMessage `json:"arguments"`
	Result      string          `json:"result"`
	Status      ToolCallStatus  `json:"status"`
	MCPBareName string          `json:"mcp_bare_name,omitempty"`

	// Title is the resolved display name for MCP tools that declare one
	// (title > annotations.title, resolved at capture). When empty the webapp
	// prettifies the bare name. Visible to non-requesters like Name.
	Title string `json:"title,omitempty"`

	// UserInteraction mirrors Tool.UserInteraction so the webapp can render
	// the matching interaction UI (e.g. a question card) for pending calls.
	UserInteraction string `json:"user_interaction,omitempty"`

	// WouldAutoExecute marks any pending call that passed the auto-execution
	// policy. The webapp must not show approval controls for it; the server
	// re-checks the policy before executing it on resume.
	WouldAutoExecute bool `json:"would_auto_execute,omitempty"`

	// ServerOrigin identifies the MCP server this tool came from (the BaseURL).
	// Empty for built-in tools. Used for auto-approval decisions.
	ServerOrigin string `json:"server_origin,omitempty"`
}

// SanitizeNonPrintableChars replaces non-printable Unicode characters with their
// escaped representation [U+XXXX] to prevent text spoofing attacks such as
// bidirectional text attacks that can make URLs appear to point to different domains.
// Uses [U+XXXX] format instead of \uXXXX to avoid JSON parsers converting it back.
// Allows newline, tab, and carriage return for JSON formatting.
// Also escapes variation selectors and other default ignorable code points which
// are technically "printable" but render invisibly and can be used for spoofing.
func SanitizeNonPrintableChars(s string) string {
	// Quick scan: check if any character needs escaping.
	// This avoids allocation for the common case of clean strings.
	needsEscape := false
	for _, r := range s {
		if !isSafeRune(r) {
			needsEscape = true
			break
		}
	}
	if !needsEscape {
		return s
	}

	var result strings.Builder
	result.Grow(len(s))

	for _, r := range s {
		if isSafeRune(r) {
			result.WriteRune(r)
		} else {
			fmt.Fprintf(&result, "[U+%04X]", r)
		}
	}
	return result.String()
}

// isSafeRune reports whether a rune can pass through without escaping.
func isSafeRune(r rune) bool {
	// Fast path: printable ASCII characters (space through tilde)
	if r >= 0x20 && r <= 0x7E {
		return true
	}
	// Allow formatting control characters needed for JSON
	if r == '\n' || r == '\t' || r == '\r' {
		return true
	}
	// For non-ASCII, check if printable and not in a problematic category
	if r > 0x7E {
		return unicode.IsPrint(r) &&
			!unicode.Is(unicode.Variation_Selector, r) &&
			!unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r)
	}
	return false
}

// SanitizeArguments sanitizes the Arguments field to prevent
// bidirectional text and other Unicode spoofing attacks.
// Also ensures Arguments is valid JSON (defaults to "{}" if empty/nil).
func (tc *ToolCall) SanitizeArguments() {
	if len(tc.Arguments) == 0 {
		tc.Arguments = json.RawMessage("{}")
		return
	}
	tc.Arguments = json.RawMessage(SanitizeNonPrintableChars(string(tc.Arguments)))
}

type ToolArgumentGetter func(args any) error

// ToolAuthError represents an authentication error that occurred during tool creation
type ToolAuthError struct {
	ServerName   string `json:"server_name"`
	ServerOrigin string `json:"server_origin"`
	AuthURL      string `json:"auth_url"`
	Error        error  `json:"error"`
}

type ToolStore struct {
	tools            map[string]Tool
	unloadedMCPTools map[string]Tool
	authErrors       []ToolAuthError
}

// ToolLookup describes how a tool call name resolved in a ToolStore.
type ToolLookup struct {
	Tool         Tool
	RuntimeName  string
	BareName     string
	ServerOrigin string
}

// NewJSONSchemaFromStruct creates a JSONSchema from a Go struct using generics
// It's a helper function for tool providers that currently define schemas as structs
func NewJSONSchemaFromStruct[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Sprintf("failed to create JSON schema from struct: %v", err))
	}

	return schema
}

func NewToolStore() *ToolStore {
	return &ToolStore{
		tools:      make(map[string]Tool),
		authErrors: []ToolAuthError{},
	}
}

func (s *ToolStore) AddTools(tools []Tool) {
	for _, tool := range tools {
		s.tools[tool.Name] = tool
		delete(s.unloadedMCPTools, tool.Name)
	}
}

// LookupTool resolves exact names and unique bare MCP names, optionally scoped
// to a server origin.
func (s *ToolStore) LookupTool(name, serverOrigin string) (ToolLookup, bool) {
	if s == nil || name == "" {
		return ToolLookup{}, false
	}
	if tool, ok := s.tools[name]; ok && (serverOrigin == "" || tool.ServerOrigin == serverOrigin) {
		return toolLookup(tool), true
	}
	if !IsBareMCPToolName(name) {
		return ToolLookup{}, false
	}

	var matched Tool
	found := false
	for toolName, tool := range s.tools {
		if tool.ServerOrigin == "" || BareMCPToolName(toolName) != name {
			continue
		}
		if serverOrigin != "" && tool.ServerOrigin != serverOrigin {
			continue
		}
		if found {
			return ToolLookup{}, false
		}
		matched = tool
		found = true
	}
	if !found {
		return ToolLookup{}, false
	}
	return toolLookup(matched), true
}

func toolLookup(tool Tool) ToolLookup {
	return ToolLookup{
		Tool:         tool,
		RuntimeName:  tool.Name,
		BareName:     BareMCPToolName(tool.Name),
		ServerOrigin: tool.ServerOrigin,
	}
}

// EnrichToolCallOptions controls how EnrichToolCall fills a tool call from the store.
type EnrichToolCallOptions struct {
	// OverwriteDescription replaces an existing Description with the store's
	// value. Rehydration trusts the store; approval preserves the model's text.
	OverwriteDescription bool
	// BareNameFallback retries the lookup by MCPBareName when the primary
	// (name, origin) lookup misses (needed when rehydrating persisted blocks).
	BareNameFallback bool
}

// EnrichToolCall fills a tool call's Description, Title, ServerOrigin, and
// MCPBareName from the resolved store entry. MCPBareName is only set for MCP
// tools (those with a server origin); builtins are left untouched. Title and
// Description follow the same overwrite semantics: rehydration trusts the store
// (OverwriteDescription), approval preserves any value already present.
func EnrichToolCall(tc *ToolCall, store *ToolStore, opts EnrichToolCallOptions) {
	if tc == nil || store == nil {
		return
	}
	lookup, ok := store.LookupTool(tc.Name, tc.ServerOrigin)
	if !ok && opts.BareNameFallback && tc.MCPBareName != "" {
		lookup, ok = store.LookupTool(tc.MCPBareName, tc.ServerOrigin)
	}
	if !ok {
		return
	}
	tool := lookup.Tool
	if opts.OverwriteDescription || tc.Description == "" {
		tc.Description = tool.Description
	}
	if opts.OverwriteDescription || tc.Title == "" {
		tc.Title = tool.Title
	}
	tc.UserInteraction = tool.UserInteraction
	if tc.ServerOrigin == "" {
		tc.ServerOrigin = lookup.ServerOrigin
	}
	if tc.MCPBareName == "" && lookup.ServerOrigin != "" {
		tc.MCPBareName = lookup.BareName
	}
}

func (s *ToolStore) lookupTool(name string) (Tool, bool) {
	lookup, ok := s.LookupTool(name, "")
	return lookup.Tool, ok
}

func (s *ToolStore) ResolveTool(ctx context.Context, name string, argsGetter ToolArgumentGetter, llmCtx *Context) (string, error) {
	return s.ResolveToolCall(ctx, name, ToolCallInfo{}, argsGetter, llmCtx)
}

// ToolCallInfo describes the call being resolved, for tracing.
type ToolCallInfo struct {
	// ID is the model-assigned tool call ID.
	ID string
	// Execution is telemetry.ToolExecutionAuto when the call ran without
	// asking the user, or telemetry.ToolExecutionApproved after approval.
	Execution string
}

// ResolveToolCall runs the named tool inside the single "resolve tool" span.
// The span records the call's identity, outcome and result size; the
// arguments and result themselves are never attached.
func (s *ToolStore) ResolveToolCall(ctx context.Context, name string, info ToolCallInfo, argsGetter ToolArgumentGetter, llmCtx *Context) (string, error) {
	attrs := []attribute.KeyValue{telemetry.ToolName.String(name)}
	if info.ID != "" {
		attrs = append(attrs, telemetry.ToolID.String(info.ID))
	}
	if info.Execution != "" {
		attrs = append(attrs, telemetry.ToolExecution.String(info.Execution))
	}
	ctx, span := telemetry.Tracer().Start(ctx, "resolve tool", trace.WithAttributes(attrs...))
	defer span.End()

	tool, ok := s.lookupTool(name)
	if !ok {
		err := errors.New("unknown tool " + name)
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, err.Error())
		span.SetAttributes(telemetry.ToolStatus.String("error"))
		return "", err
	}
	result, err := tool.Resolver(ctx, llmCtx, argsGetter)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, "tool resolution failed")
		span.SetAttributes(telemetry.ToolStatus.String("error"))
		return result, err
	}
	span.SetAttributes(
		telemetry.ToolStatus.String("success"),
		telemetry.ToolResultBytes.Int(len(result)),
		telemetry.ToolResultTokens.Int(EstimateTokens(result)),
	)
	return result, err
}

// GetTools returns the tools sorted by name. Requests list tools in this
// order, and the order must not change between requests: tools lead the
// prompt prefix, so any change defeats provider prompt caching.
func (s *ToolStore) GetTools() []Tool {
	result := make([]Tool, 0, len(s.tools))
	for _, tool := range s.tools {
		result = append(result, tool)
	}
	slices.SortFunc(result, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	return result
}

// GetTool returns a pointer to a tool by name, or nil if not found
func (s *ToolStore) GetTool(name string) *Tool {
	if tool, ok := s.lookupTool(name); ok {
		return &tool
	}
	return nil
}

func (s *ToolStore) SetUnloadedMCPTools(tools []Tool) {
	if s == nil {
		return
	}
	if len(tools) == 0 {
		s.unloadedMCPTools = nil
		return
	}

	s.unloadedMCPTools = make(map[string]Tool, len(tools))
	for _, tool := range tools {
		if tool.Name == "" || s.GetTool(tool.Name) != nil {
			continue
		}
		s.unloadedMCPTools[tool.Name] = tool
	}
	if len(s.unloadedMCPTools) == 0 {
		s.unloadedMCPTools = nil
	}
}

// LoadMCPTools moves the named tools from the unloaded MCP set into the active
// tool store, returning the tools that were loaded. Names must be exact
// (namespaced) registry names; bare names are ignored.
func (s *ToolStore) LoadMCPTools(names []string) []Tool {
	if s == nil || len(names) == 0 || len(s.unloadedMCPTools) == 0 {
		return nil
	}
	loaded := make([]Tool, 0, len(names))
	for _, name := range names {
		tool, ok := s.unloadedMCPTools[name]
		if !ok {
			continue
		}
		s.tools[tool.Name] = tool
		delete(s.unloadedMCPTools, tool.Name)
		loaded = append(loaded, tool)
	}
	if len(s.unloadedMCPTools) == 0 {
		s.unloadedMCPTools = nil
	}
	return loaded
}

func (s *ToolStore) HasUnloadedMCPTools() bool {
	return s != nil && len(s.unloadedMCPTools) > 0
}

func (s *ToolStore) IsUnloadedMCPTool(name string) bool {
	if s == nil || s.GetTool(name) != nil {
		return false
	}
	_, ok := s.lookupUnloadedMCPTool(name)
	return ok
}

func (s *ToolStore) GetUnloadedMCPToolInfo(name string) (ToolInfo, bool) {
	if s == nil || s.GetTool(name) != nil {
		return ToolInfo{}, false
	}
	tool, ok := s.lookupUnloadedMCPTool(name)
	if !ok {
		return ToolInfo{}, false
	}
	return ToolInfo{Name: tool.Name, Description: tool.Description, ServerOrigin: tool.ServerOrigin}, true
}

func (s *ToolStore) lookupUnloadedMCPTool(name string) (Tool, bool) {
	tool, ok := s.unloadedMCPTools[name]
	if ok {
		return tool, true
	}
	if !IsBareMCPToolName(name) {
		return Tool{}, false
	}

	var matched Tool
	found := false
	for toolName, tool := range s.unloadedMCPTools {
		if BareMCPToolName(toolName) != name {
			continue
		}
		if found {
			return Tool{}, false
		}
		matched = tool
		found = true
	}
	if !found {
		return Tool{}, false
	}
	return matched, true
}

// HasMCPToolFromOrigin reports whether the store holds an MCP tool whose
// ServerOrigin is exactly origin, loaded or not, for which keep returns true.
// A nil keep accepts every tool. Origins are compared verbatim: configured
// servers may differ only by trailing slashes.
func (s *ToolStore) HasMCPToolFromOrigin(origin string, keep func(Tool) bool) bool {
	if s == nil || strings.TrimSpace(origin) == "" {
		return false
	}
	for _, tools := range []map[string]Tool{s.tools, s.unloadedMCPTools} {
		for _, tool := range tools {
			if tool.ServerOrigin == origin && (keep == nil || keep(tool)) {
				return true
			}
		}
	}
	return false
}

// RemoveMCPToolsFromOrigin removes every MCP tool, loaded or not, whose
// ServerOrigin is exactly origin.
func (s *ToolStore) RemoveMCPToolsFromOrigin(origin string) {
	if s == nil || strings.TrimSpace(origin) == "" {
		return
	}
	for _, tools := range []map[string]Tool{s.tools, s.unloadedMCPTools} {
		for name, tool := range tools {
			if tool.ServerOrigin == origin {
				delete(tools, name)
			}
		}
	}
}

// GetServerOrigin returns the ServerOrigin for a tool by name.
// Returns empty string if the tool is not found or has no server origin (built-in tools).
func (s *ToolStore) GetServerOrigin(toolName string) string {
	if tool, ok := s.lookupTool(toolName); ok {
		return tool.ServerOrigin
	}
	return ""
}

// KeepToolsIf removes tools for which keep returns false.
func (s *ToolStore) KeepToolsIf(keep func(Tool) bool) {
	if s == nil || keep == nil {
		return
	}
	for name, tool := range s.tools {
		if !keep(tool) {
			delete(s.tools, name)
		}
	}
}

// NormalizeMCPServerOrigin trims formatting variants used around MCP server origins.
func NormalizeMCPServerOrigin(origin string) string {
	return strings.TrimRight(strings.TrimSpace(origin), "/")
}

// NormalizeMCPServerOrigins returns unique, non-empty normalized MCP origins.
func NormalizeMCPServerOrigins(origins []string) []string {
	if len(origins) == 0 {
		return nil
	}

	normalized := make([]string, 0, len(origins))
	seen := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		origin = NormalizeMCPServerOrigin(origin)
		if origin == "" {
			continue
		}
		if _, ok := seen[origin]; ok {
			continue
		}
		seen[origin] = struct{}{}
		normalized = append(normalized, origin)
	}

	return normalized
}

// RemapEnabledMCPTools rewrites any EnabledMCPTool whose normalized ServerOrigin
// appears in remaps (keyed by NormalizeMCPServerOrigin(oldURL) -> newURL) and
// deduplicates resulting (normalized origin, tool name) pairs. It returns the
// original slice and false when no entry matched remaps.
func RemapEnabledMCPTools(tools []EnabledMCPTool, remaps map[string]string) ([]EnabledMCPTool, bool) {
	if len(tools) == 0 || len(remaps) == 0 {
		return tools, false
	}

	matched := false
	for _, t := range tools {
		if nextOrigin, ok := remaps[NormalizeMCPServerOrigin(t.ServerOrigin)]; ok && t.ServerOrigin != nextOrigin {
			matched = true
			break
		}
	}
	if !matched {
		return tools, false
	}

	remapped := make([]EnabledMCPTool, 0, len(tools))
	type toolKey struct {
		origin string
		name   string
	}
	seen := make(map[toolKey]struct{}, len(tools))
	for _, t := range tools {
		origin := t.ServerOrigin
		if nextOrigin, ok := remaps[NormalizeMCPServerOrigin(origin)]; ok && origin != nextOrigin {
			origin = nextOrigin
		}
		k := toolKey{origin: NormalizeMCPServerOrigin(origin), name: t.ToolName}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		remapped = append(remapped, EnabledMCPTool{
			ServerOrigin: origin,
			ToolName:     t.ToolName,
		})
	}
	return remapped, true
}

// RemoveToolsByServerOrigin removes all tools whose ServerOrigin matches
// any of the provided origins. This is used for user-disabled provider
// filtering in Copilot DM contexts.
func (s *ToolStore) RemoveToolsByServerOrigin(disabledOrigins []string) {
	if s == nil || len(disabledOrigins) == 0 {
		return
	}

	normalizedOrigins := NormalizeMCPServerOrigins(disabledOrigins)
	if len(normalizedOrigins) == 0 {
		return
	}

	disabledSet := make(map[string]bool, len(normalizedOrigins))
	for _, origin := range normalizedOrigins {
		disabledSet[origin] = true
	}
	for name, tool := range s.tools {
		if disabledSet[NormalizeMCPServerOrigin(tool.ServerOrigin)] {
			delete(s.tools, name)
		}
	}
	for name, tool := range s.unloadedMCPTools {
		if disabledSet[NormalizeMCPServerOrigin(tool.ServerOrigin)] {
			delete(s.unloadedMCPTools, name)
		}
	}
	if len(s.unloadedMCPTools) == 0 {
		s.unloadedMCPTools = nil
	}
}

// BuiltinToolsOrigin is the allowlist origin under which EnabledMCPTools name
// built-in tools. The tools themselves have an empty ServerOrigin.
const BuiltinToolsOrigin = "builtin://mattermost-agents"

// FilterScopedOptInTools drops the built-in tools marked ScopedOptIn that the
// allowlist does not name under BuiltinToolsOrigin. Only an exact name
// matches; a wildcard entry opts in nothing.
func FilterScopedOptInTools(tools []Tool, allowlist []EnabledMCPTool) []Tool {
	named := make(map[string]bool)
	for _, entry := range allowlist {
		if NormalizeMCPServerOrigin(entry.ServerOrigin) == BuiltinToolsOrigin {
			named[entry.ToolName] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(tools), func(tool Tool) bool {
		return tool.ScopedOptIn && !named[tool.Name]
	})
}

// ScopedUnsupportedMetaKey is the MCP tool _meta key through which the embedded
// Mattermost server marks a tool as ScopedUnsupported.
const ScopedUnsupportedMetaKey = "mattermost-agents/scoped_unsupported"

// MCPServerToolWildcard in EnabledMCPTool.ToolName means every tool from that ServerOrigin is allowed.
const MCPServerToolWildcard = "*"

const MCPToolNameSeparator = "__"

func NamespaceMCPToolName(serverSlug, bareToolName string) string {
	if serverSlug == "" || bareToolName == "" {
		return bareToolName
	}
	return serverSlug + MCPToolNameSeparator + bareToolName
}

func BareMCPToolName(toolName string) string {
	_, bareName, ok := strings.Cut(toolName, MCPToolNameSeparator)
	if !ok {
		return toolName
	}
	return bareName
}

// IsBareMCPToolName reports whether name is non-empty and has no MCP server
// namespace prefix (e.g. "get_issue" rather than "jira__get_issue").
func IsBareMCPToolName(name string) bool {
	return name != "" && BareMCPToolName(name) == name
}

func MCPToolNameMatches(runtimeName, configuredName string) bool {
	return runtimeName == configuredName || BareMCPToolName(runtimeName) == configuredName
}

// mcpToolAllowed reports whether a tool passes the allowlist filter. Built-in
// tools (empty ServerOrigin) always pass. MCP tools pass when the allowlist
// map contains the key for either the namespaced runtime name or the bare
// name (see BareMCPToolName). Allowlist keys use the format
// "serverOrigin\x00toolName".
func mcpToolAllowed(tool Tool, allowlist map[string]bool) bool {
	origin := NormalizeMCPServerOrigin(tool.ServerOrigin)
	if origin == "" {
		return true
	}
	if allowlist[origin+"\x00"+tool.Name] {
		return true
	}
	return allowlist[origin+"\x00"+BareMCPToolName(tool.Name)]
}

// FilterMCPToolsByAllowlist returns a new slice containing every built-in tool
// (empty ServerOrigin) plus every MCP tool whose (ServerOrigin, Name) pair is
// present in the allowlist map. Allowlist keys use the format
// "serverOrigin\x00toolName"; both the namespaced runtime name and the bare
// name (see BareMCPToolName) are checked, so persisted allowlists with legacy
// bare names continue to match.
//
// An empty or nil allowlist drops every MCP tool while still keeping built-in
// tools. The input slice is never mutated. Use
// FilterMCPToolsByEnabledAllowlist for EnabledMCPTool wildcard semantics.
func FilterMCPToolsByAllowlist(tools []Tool, allowlist map[string]bool) []Tool {
	if len(tools) == 0 {
		return tools
	}
	filtered := make([]Tool, 0, len(tools))
	for _, tool := range tools {
		if mcpToolAllowed(tool, allowlist) {
			filtered = append(filtered, tool)
		}
	}
	return filtered
}

func mcpToolAllowlist(tools []Tool, allowlist []EnabledMCPTool) map[string]bool {
	allowed := make(map[string]bool, len(allowlist))
	wildcardOrigins := make(map[string]bool, len(allowlist))
	for _, t := range allowlist {
		origin := NormalizeMCPServerOrigin(t.ServerOrigin)
		if t.ToolName == MCPServerToolWildcard {
			wildcardOrigins[origin] = true
			continue
		}
		allowed[origin+"\x00"+t.ToolName] = true
	}
	if len(wildcardOrigins) > 0 {
		for _, tool := range tools {
			origin := NormalizeMCPServerOrigin(tool.ServerOrigin)
			if wildcardOrigins[origin] {
				allowed[origin+"\x00"+tool.Name] = true
			}
		}
	}
	return allowed
}

// FilterMCPToolsByEnabledAllowlist filters a plain tool slice using configured
// MCP allowlist entries, including wildcard expansion and normalized origins.
func FilterMCPToolsByEnabledAllowlist(tools []Tool, allowlist []EnabledMCPTool) []Tool {
	if len(tools) == 0 {
		return tools
	}
	return FilterMCPToolsByAllowlist(tools, mcpToolAllowlist(tools, allowlist))
}

// FilterMCPToolsByExplicitAllowlist is FilterMCPToolsByEnabledAllowlist
// without wildcard expansion: an MCP tool passes only when an allowlist entry
// names it.
func FilterMCPToolsByExplicitAllowlist(tools []Tool, allowlist []EnabledMCPTool) []Tool {
	if len(tools) == 0 {
		return tools
	}
	return FilterMCPToolsByAllowlist(tools, mcpToolAllowlist(nil, allowlist))
}

// RetainOnlyMCPTools filters the tool store to only retain MCP tools whose
// (ServerOrigin, Name) pair appears in the allowlist. Built-in tools (those
// with empty ServerOrigin) are never removed by this method.
//
// An empty or nil allowlist removes all MCP tools. Callers that want to keep
// every MCP tool (e.g. agents with AutoEnableNewMCPTools=true) should skip
// calling this method entirely.
func (s *ToolStore) RetainOnlyMCPTools(allowlist []EnabledMCPTool) {
	if s == nil {
		return
	}

	allowed := mcpToolAllowlist(s.GetTools(), allowlist)
	for name, tool := range s.tools {
		if mcpToolAllowed(tool, allowed) {
			continue
		}
		delete(s.tools, name)
	}
}

// GetToolsInfo returns basic information (name and description) about all tools in the store.
// This is useful for informing LLMs about tools that are available in other contexts
// (e.g., DM-only tools when in a channel).
func (s *ToolStore) GetToolsInfo() []ToolInfo {
	if s == nil || len(s.tools) == 0 {
		return nil
	}
	result := make([]ToolInfo, 0, len(s.tools))
	for _, tool := range s.tools {
		result = append(result, ToolInfo{
			Name:         tool.Name,
			Description:  tool.Description,
			ServerOrigin: tool.ServerOrigin,
		})
	}
	return result
}

// AddAuthError adds an authentication error to the tool store
func (s *ToolStore) AddAuthError(authError ToolAuthError) {
	s.authErrors = append(s.authErrors, authError)
}

// GetAuthErrors returns all authentication errors collected during tool creation
func (s *ToolStore) GetAuthErrors() []ToolAuthError {
	return s.authErrors
}
