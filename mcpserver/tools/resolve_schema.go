// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// ResolveKind identifies the Mattermost entity kind that a tool argument value
// refers to, driving client-side ID resolution on approval cards.
type ResolveKind string

const (
	ResolveKindUser            ResolveKind = "user"
	ResolveKindUserOrUsername  ResolveKind = "user_or_username"
	ResolveKindChannel         ResolveKind = "channel"
	ResolveKindChannelOrName   ResolveKind = "channel_or_name"
	ResolveKindTeam            ResolveKind = "team"
	ResolveKindPost            ResolveKind = "post"
	ResolveKindFile            ResolveKind = "file"
	ResolveKindBookmark        ResolveKind = "bookmark"
	ResolveKindScheduledPost   ResolveKind = "scheduled_post"
	ResolveKindGroup           ResolveKind = "group"
	ResolveKindSyncable        ResolveKind = "syncable"
	ResolveKindRole            ResolveKind = "role"
	ResolveKindSidebarCategory ResolveKind = "sidebar_category"
	ResolveKindAgent           ResolveKind = "agent"
	ResolveKindService         ResolveKind = "service"
	ResolveKindSkill           ResolveKind = "skill"
	ResolveKindConversation    ResolveKind = "conversation"
	ResolveKindCPAFieldMap     ResolveKind = "cpa_field_map"
	ResolveKindPreferenceList  ResolveKind = "preference_list"
)

// allResolveKinds lists every supported ResolveKind in deterministic order for
// validation and TypeScript union generation.
var allResolveKinds = []ResolveKind{
	ResolveKindUser,
	ResolveKindUserOrUsername,
	ResolveKindChannel,
	ResolveKindChannelOrName,
	ResolveKindTeam,
	ResolveKindPost,
	ResolveKindFile,
	ResolveKindBookmark,
	ResolveKindScheduledPost,
	ResolveKindGroup,
	ResolveKindSyncable,
	ResolveKindRole,
	ResolveKindSidebarCategory,
	ResolveKindAgent,
	ResolveKindService,
	ResolveKindSkill,
	ResolveKindConversation,
	ResolveKindCPAFieldMap,
	ResolveKindPreferenceList,
}

// ResolveDescriptor describes how one tool argument field resolves to a
// human-readable Mattermost entity handle.
type ResolveDescriptor struct {
	Kind         ResolveKind
	ChannelField string
	TeamField    string
	TypeField    string
}

// ParseResolveTag parses a struct field's `resolve:"..."` tag.
// Syntax: `<kind>[,channel=<field>][,team=<field>][,type=<field>]`.
func ParseResolveTag(tag string) (ResolveDescriptor, error) {
	parts := strings.Split(tag, ",")
	kind := ResolveKind(strings.TrimSpace(parts[0]))
	if !slices.Contains(allResolveKinds, kind) {
		return ResolveDescriptor{}, fmt.Errorf("unknown resolve kind %q", kind)
	}

	desc := ResolveDescriptor{Kind: kind}
	for _, rawOpt := range parts[1:] {
		opt := strings.TrimSpace(rawOpt)
		key, val, ok := strings.Cut(opt, "=")
		if !ok || key == "" || val == "" {
			return ResolveDescriptor{}, fmt.Errorf("invalid resolve tag option %q", rawOpt)
		}
		switch key {
		case "channel":
			desc.ChannelField = val
		case "team":
			desc.TeamField = val
		case "type":
			desc.TypeField = val
		default:
			return ResolveDescriptor{}, fmt.Errorf("unknown resolve tag option %q", key)
		}
	}

	if desc.Kind == ResolveKindBookmark && desc.ChannelField == "" {
		return ResolveDescriptor{}, fmt.Errorf("bookmark resolve tag requires channel=<field>")
	}
	if desc.Kind == ResolveKindSyncable && desc.TypeField == "" {
		return ResolveDescriptor{}, fmt.Errorf("syncable resolve tag requires type=<field>")
	}
	if desc.Kind == ResolveKindSidebarCategory && desc.TeamField == "" {
		return ResolveDescriptor{}, fmt.Errorf("sidebar_category resolve tag requires team=<field>")
	}

	return desc, nil
}

type schemaStubConfig struct{}

func (schemaStubConfig) GetMMServerURL() string         { return "http://localhost:8065" }
func (schemaStubConfig) GetMMInternalServerURL() string { return "" }
func (schemaStubConfig) GetDevMode() bool               { return true }
func (schemaStubConfig) GetTrackAIGenerated() bool      { return false }

type schemaStubAgentBackend struct{ AgentBackend }
type schemaStubAutoReplyBackend struct{ AutoReplyBackend }
type schemaStubConversationBackend struct{ ConversationBackend }
type schemaStubSkillBackend struct{ SkillBackend }

// AllCatalogTools returns every MCPTool that MattermostToolProvider can
// register across core, plugin-backed, and dev groups, for schema extraction
// and CI exhaustiveness checks.
func AllCatalogTools() []MCPTool {
	p := NewMattermostToolProvider(
		nil,
		nil,
		schemaStubConfig{},
		AccessModeRemote,
		nil,
		nil,
		func() bool { return true },
		PluginBackends{
			Agents:        schemaStubAgentBackend{},
			AutoReply:     schemaStubAutoReplyBackend{},
			Conversations: schemaStubConversationBackend{},
			Skills:        schemaStubSkillBackend{},
		},
	)
	return p.mcpTools()
}

// ExtractToolIDSchema reflects over every tool's ArgsType and returns the map
// of toolName -> jsonFieldName -> ResolveDescriptor.
func ExtractToolIDSchema(tools []MCPTool) (map[string]map[string]ResolveDescriptor, error) {
	result := make(map[string]map[string]ResolveDescriptor)

	for _, tool := range tools {
		if tool.ArgsType == nil {
			return nil, fmt.Errorf("tool %q has nil ArgsType", tool.Name)
		}
		t := tool.ArgsType
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct {
			return nil, fmt.Errorf("tool %q ArgsType %v is not a struct", tool.Name, t)
		}

		allJSONFields := make(map[string]bool)
		for field := range t.Fields() {
			if name := jsonFieldName(field); name != "" {
				allJSONFields[name] = true
			}
		}

		fields := make(map[string]ResolveDescriptor)
		for field := range t.Fields() {
			name := jsonFieldName(field)
			if name == "" {
				continue
			}
			tag := field.Tag.Get("resolve")
			if tag == "" || tag == "-" {
				continue
			}
			desc, err := ParseResolveTag(tag)
			if err != nil {
				return nil, fmt.Errorf("tool %q field %q: %w", tool.Name, name, err)
			}
			for _, ref := range []struct {
				label string
				field string
			}{
				{"channel", desc.ChannelField},
				{"team", desc.TeamField},
				{"type", desc.TypeField},
			} {
				if ref.field != "" && !allJSONFields[ref.field] {
					return nil, fmt.Errorf("tool %q field %q resolve %s references unknown sibling field %q", tool.Name, name, ref.label, ref.field)
				}
			}
			fields[name] = desc
		}
		if len(fields) > 0 {
			result[tool.Name] = fields
		}
	}

	return result, nil
}

// GenerateEmbeddedToolIDSchemaTS renders the checked-in TypeScript schema
// manifest for webapp/src/components/embedded_tool_id_schema.generated.ts.
func GenerateEmbeddedToolIDSchemaTS() (string, error) {
	schema, err := ExtractToolIDSchema(AllCatalogTools())
	if err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.\n")
	b.WriteString("// See LICENSE.txt for license information.\n\n")
	b.WriteString("// Code generated by `make generate-tool-id-schema` from mcpserver/tools; DO NOT EDIT.\n\n")
	fmt.Fprintf(&b, "export const MAX_RESOLVED_IDS_PER_KIND = %d;\n\n", MaxBulkIDs)

	b.WriteString("export type EmbeddedToolIdKind =\n")
	for i, kind := range allResolveKinds {
		suffix := ""
		if i == len(allResolveKinds)-1 {
			suffix = ";"
		}
		fmt.Fprintf(&b, "    | '%s'%s\n", kind, suffix)
	}

	b.WriteString("\nexport interface EmbeddedToolFieldDescriptor {\n")
	b.WriteString("    readonly kind: EmbeddedToolIdKind;\n")
	b.WriteString("    readonly channelField?: string;\n")
	b.WriteString("    readonly teamField?: string;\n")
	b.WriteString("    readonly typeField?: string;\n")
	b.WriteString("}\n\n")

	b.WriteString("export const EMBEDDED_TOOL_ID_SCHEMA: Readonly<Record<string, Readonly<Record<string, EmbeddedToolFieldDescriptor>>>> = {\n")

	toolNames := make([]string, 0, len(schema))
	for name := range schema {
		toolNames = append(toolNames, name)
	}
	slices.Sort(toolNames)

	for _, toolName := range toolNames {
		fields := schema[toolName]
		fieldNames := make([]string, 0, len(fields))
		for fname := range fields {
			fieldNames = append(fieldNames, fname)
		}
		slices.Sort(fieldNames)

		parts := make([]string, 0, len(fieldNames))
		for _, fname := range fieldNames {
			desc := fields[fname]
			props := []string{fmt.Sprintf("kind: '%s'", desc.Kind)}
			if desc.ChannelField != "" {
				props = append(props, fmt.Sprintf("channelField: '%s'", desc.ChannelField))
			}
			if desc.TeamField != "" {
				props = append(props, fmt.Sprintf("teamField: '%s'", desc.TeamField))
			}
			if desc.TypeField != "" {
				props = append(props, fmt.Sprintf("typeField: '%s'", desc.TypeField))
			}
			parts = append(parts, fmt.Sprintf("%s: {%s}", fname, strings.Join(props, ", ")))
		}
		fmt.Fprintf(&b, "    %s: {%s},\n", toolName, strings.Join(parts, ", "))
	}

	b.WriteString("};\n")
	return b.String(), nil
}
