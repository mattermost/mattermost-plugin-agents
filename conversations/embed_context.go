// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost/server/public/model"
)

// EmbedContextProp is the root post property key carrying the resource
// reference for an embedded agent chat.
const EmbedContextProp = "agents_embed_context"

const maxEmbedLabelRunes = 100

var (
	embedResourceTypeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	embedResourceIDRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// ValidateEmbedContextFormat validates and normalizes the syntax of an
// EmbedContext reference. It does not check whether plugin_id is currently
// registered or enabled.
func ValidateEmbedContextFormat(ref *llm.EmbedContext) (*llm.EmbedContext, error) {
	if ref == nil {
		return nil, fmt.Errorf("embed context is nil")
	}
	if strings.TrimSpace(ref.PluginID) == "" {
		return nil, fmt.Errorf("plugin_id is required")
	}
	if !embedResourceTypeRe.MatchString(ref.ResourceType) {
		return nil, fmt.Errorf("invalid resource_type %q", ref.ResourceType)
	}
	if !embedResourceIDRe.MatchString(ref.ResourceID) {
		return nil, fmt.Errorf("invalid resource_id %q", ref.ResourceID)
	}

	cleanedLabel := stripEmbedControlChars(ref.Label)
	if utf8.RuneCountInString(cleanedLabel) > maxEmbedLabelRunes {
		return nil, fmt.Errorf("label exceeds %d characters", maxEmbedLabelRunes)
	}

	return &llm.EmbedContext{
		PluginID:     ref.PluginID,
		ResourceType: ref.ResourceType,
		ResourceID:   ref.ResourceID,
		Label:        cleanedLabel,
	}, nil
}

func stripEmbedControlChars(s string) string {
	if s == "" {
		return ""
	}
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(cleaned)
}

func parseEmbedContextProp(raw any) (*llm.EmbedContext, error) {
	switch v := raw.(type) {
	case *llm.EmbedContext:
		if v == nil {
			return nil, fmt.Errorf("embed context prop is nil")
		}
		cp := *v
		return &cp, nil
	case llm.EmbedContext:
		return &v, nil
	case map[string]any:
		ref := &llm.EmbedContext{}
		for key, dest := range map[string]*string{
			"plugin_id":     &ref.PluginID,
			"resource_type": &ref.ResourceType,
			"resource_id":   &ref.ResourceID,
			"label":         &ref.Label,
		} {
			val, exists := v[key]
			if !exists || val == nil {
				continue
			}
			str, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("field %s must be a string", key)
			}
			*dest = str
		}
		return ref, nil
	default:
		return nil, fmt.Errorf("unsupported embed context prop type %T", raw)
	}
}

func embedContextPropMap(ref *llm.EmbedContext) map[string]any {
	m := map[string]any{
		"plugin_id":     ref.PluginID,
		"resource_type": ref.ResourceType,
		"resource_id":   ref.ResourceID,
	}
	if ref.Label != "" {
		m["label"] = ref.Label
	}
	return m
}

func (c *Conversations) lookupEnabledPluginMCPServer(pluginID string) (mcp.PluginServerConfig, bool) {
	if c.contextBuilder == nil || pluginID == "" {
		return mcp.PluginServerConfig{}, false
	}
	cfg, ok := c.contextBuilder.LookupEnabledPluginMCPServer(pluginID)
	if !ok {
		return mcp.PluginServerConfig{}, false
	}
	if c.mmClient != nil {
		if serverCfg := c.mmClient.GetConfig(); serverCfg != nil && serverCfg.PluginSettings.PluginStates != nil {
			if state, exists := serverCfg.PluginSettings.PluginStates[pluginID]; exists && (state == nil || !state.Enable) {
				return mcp.PluginServerConfig{}, false
			}
		}
	}
	return cfg, true
}

// extractEmbedContext reads and validates the agents_embed_context prop from a
// DM root post. Returns nil on replies, missing props, or invalid references
// (logging invalid references at debug).
func (c *Conversations) extractEmbedContext(post *model.Post) *llm.EmbedContext {
	if post == nil || post.RootId != "" {
		return nil
	}
	raw := post.GetProp(EmbedContextProp)
	if raw == nil {
		return nil
	}

	parsed, err := parseEmbedContextProp(raw)
	if err != nil {
		if c.mmClient != nil {
			c.mmClient.LogDebug("Ignoring invalid agents_embed_context prop", "post_id", post.Id, "error", err.Error())
		}
		return nil
	}

	ref, err := ValidateEmbedContextFormat(parsed)
	if err != nil {
		if c.mmClient != nil {
			c.mmClient.LogDebug("Ignoring invalid agents_embed_context prop", "post_id", post.Id, "error", err.Error())
		}
		return nil
	}

	pluginCfg, ok := c.lookupEnabledPluginMCPServer(ref.PluginID)
	if !ok {
		if c.mmClient != nil {
			c.mmClient.LogDebug("Ignoring agents_embed_context for unregistered or disabled plugin MCP server", "post_id", post.Id, "plugin_id", ref.PluginID)
		}
		return nil
	}

	ref.PluginName = stripEmbedControlChars(pluginCfg.Name)
	return ref
}
