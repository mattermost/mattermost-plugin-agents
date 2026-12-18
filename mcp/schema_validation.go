// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// maxToolPropertyKeyLen matches Anthropic's tool input_schema property-key
	// rule (^[a-zA-Z0-9_.-]{1,64}$), which is also enforced by Bedrock Claude
	// and is the strictest portable rule across all supported providers.
	maxToolPropertyKeyLen    = 64
	maxSchemaValidationDepth = 64
)

// isValidToolPropertyKey reports whether key satisfies ^[a-zA-Z0-9_.-]{1,64}$.
func isValidToolPropertyKey(key string) bool {
	if key == "" || len(key) > maxToolPropertyKeyLen {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '_' && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

// dropInvalidSchemaTools returns tools without the ones whose input schema has
// a property key some providers reject, which would fail every request that
// carries the tool. It runs where a session's tools are listed, so every
// catalog built from the session and the admin tool review agree, and it
// warns once per listing.
func dropInvalidSchemaTools(tools map[string]*mcp.Tool, log pluginapi.LogService, userID, serverLabel string) map[string]*mcp.Tool {
	var valid map[string]*mcp.Tool
	for name, tool := range tools {
		invalidKey, invalid := findInvalidToolSchemaPropertyKey(tool.InputSchema)
		if !invalid {
			continue
		}
		if valid == nil {
			valid = maps.Clone(tools)
		}
		delete(valid, name)
		log.Warn("Skipping MCP tool with invalid input schema property key",
			"userID", userID,
			"serverID", serverLabel,
			"tool", name,
			"invalidKey", invalidKey)
	}
	if valid == nil {
		return tools
	}
	return valid
}

// findInvalidToolSchemaPropertyKey walks a JSON Schema (top-level properties
// and nested subschemas) and returns the first property key that violates
// ^[a-zA-Z0-9_.-]{1,64}$. Keys of $defs, definitions, dependentSchemas, and
// patternProperties are not validated themselves, though their subschemas are.
func findInvalidToolSchemaPropertyKey(schema any) (string, bool) {
	if schema == nil {
		return "", false
	}

	var schemaMap map[string]any
	switch s := schema.(type) {
	case map[string]any:
		schemaMap = s
	case json.RawMessage:
		if err := json.Unmarshal(s, &schemaMap); err != nil {
			return "", false
		}
	default:
		data, err := json.Marshal(schema)
		if err != nil {
			return "", false
		}
		if err := json.Unmarshal(data, &schemaMap); err != nil {
			return "", false
		}
	}

	return findInvalidPropertyKeyInSchema(schemaMap, 0)
}

func findInvalidPropertyKeyInSchema(node map[string]any, depth int) (string, bool) {
	if node == nil || depth > maxSchemaValidationDepth {
		return "", false
	}

	if props, ok := node["properties"].(map[string]any); ok {
		keys := slices.Sorted(maps.Keys(props))
		for _, key := range keys {
			if !isValidToolPropertyKey(key) {
				return key, true
			}
		}
		for _, key := range keys {
			if sub, ok := props[key].(map[string]any); ok {
				if bad, invalid := findInvalidPropertyKeyInSchema(sub, depth+1); invalid {
					return bad, true
				}
			}
		}
	}

	switch items := node["items"].(type) {
	case map[string]any:
		if bad, invalid := findInvalidPropertyKeyInSchema(items, depth+1); invalid {
			return bad, true
		}
	case []any:
		if bad, invalid := findInvalidPropertyKeyInSchemaList(items, depth+1); invalid {
			return bad, true
		}
	}

	for _, kw := range []string{"prefixItems", "anyOf", "oneOf", "allOf"} {
		if list, ok := node[kw].([]any); ok {
			if bad, invalid := findInvalidPropertyKeyInSchemaList(list, depth+1); invalid {
				return bad, true
			}
		}
	}

	for _, kw := range []string{"additionalProperties", "not", "if", "then", "else", "contains", "propertyNames"} {
		if sub, ok := node[kw].(map[string]any); ok {
			if bad, invalid := findInvalidPropertyKeyInSchema(sub, depth+1); invalid {
				return bad, true
			}
		}
	}

	// Definition names and patternProperties regexes are not property keys,
	// but subschemas defined under them can declare object properties.
	for _, kw := range []string{"$defs", "definitions", "dependentSchemas", "patternProperties"} {
		if subMap, ok := node[kw].(map[string]any); ok {
			for _, key := range slices.Sorted(maps.Keys(subMap)) {
				if sub, ok := subMap[key].(map[string]any); ok {
					if bad, invalid := findInvalidPropertyKeyInSchema(sub, depth+1); invalid {
						return bad, true
					}
				}
			}
		}
	}

	return "", false
}

func findInvalidPropertyKeyInSchemaList(list []any, depth int) (string, bool) {
	for _, item := range list {
		if sub, ok := item.(map[string]any); ok {
			if bad, invalid := findInvalidPropertyKeyInSchema(sub, depth); invalid {
				return bad, true
			}
		}
	}
	return "", false
}
