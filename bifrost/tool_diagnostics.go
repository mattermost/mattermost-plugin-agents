// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/maximhq/bifrost/core/providers/anthropic"
	"github.com/maximhq/bifrost/core/schemas"
)

var (
	// Gemini and Vertex nest function tools under tools[0].function_declarations[N].
	// Match this before tools[N] so we resolve the function index, not the outer 0.
	functionDeclIndexRe = regexp.MustCompile(`\bfunction_declarations\[(\d+)\]`)
	// Anthropic and Bedrock report tools.N; OpenAI, Azure, Mistral, and Cohere report tools[N].
	toolIndexRe = regexp.MustCompile(`\btools(?:\.(\d+)|\[(\d+)\])`)
)

// sentToolsKey stores an *atomic.Pointer[sentToolsSnapshot] on a BifrostContext
// holding the tool names actually sent on the current attempt (primary or fallback).
type sentToolsKey struct{}

type sentToolsSnapshot struct {
	provider      schemas.ModelProvider
	model         string
	allTools      []string
	functionTools []string
}

func trackSentTools(ctx *schemas.BifrostContext) {
	if ctx == nil {
		return
	}
	ctx.SetValue(sentToolsKey{}, new(atomic.Pointer[sentToolsSnapshot]))
}

func recordSentTools(ctx *schemas.BifrostContext, req *schemas.BifrostRequest, baseProvider schemas.ModelProvider, chatOnly bool) {
	if ctx == nil || req == nil {
		return
	}
	slot, ok := ctx.Value(sentToolsKey{}).(*atomic.Pointer[sentToolsSnapshot])
	if !ok || slot == nil {
		return
	}
	provider, model, _ := req.GetRequestFields()
	allTools, functionTools := sentToolNamesForRequest(req, baseProvider, chatOnly)
	slot.Store(&sentToolsSnapshot{
		provider:      provider,
		model:         model,
		allTools:      allTools,
		functionTools: functionTools,
	})
}

// parseProviderToolIndex extracts a rejected tool index from a provider error
// message. functionOnly is true when the index addresses only function
// declarations (Gemini/Vertex's function_declarations[N]) rather than the
// combined native+function tools array.
func parseProviderToolIndex(message string) (index int, functionOnly bool, ok bool) {
	if matches := functionDeclIndexRe.FindStringSubmatch(message); len(matches) == 2 {
		idx, err := strconv.Atoi(matches[1])
		if err != nil || idx < 0 {
			return 0, false, false
		}
		return idx, true, true
	}
	if matches := toolIndexRe.FindStringSubmatch(message); len(matches) == 3 {
		raw := matches[1]
		if raw == "" {
			raw = matches[2]
		}
		idx, err := strconv.Atoi(raw)
		if err != nil || idx < 0 {
			return 0, false, false
		}
		return idx, false, true
	}
	return 0, false, false
}

// sentToolNamesForRequest returns the ordered tool names as sent to the
// provider for req: allTools matches the wire tools[] array (including native
// tools that survive Bifrost's provider conversion), and functionTools contains
// only the function declarations (matching Gemini's function_declarations[]).
func sentToolNamesForRequest(req *schemas.BifrostRequest, baseProvider schemas.ModelProvider, chatOnly bool) (allTools []string, functionTools []string) {
	if req == nil {
		return nil, nil
	}

	if req.ChatRequest != nil && req.ChatRequest.Params != nil {
		tools := req.ChatRequest.Params.Tools
		allTools = make([]string, 0, len(tools))
		functionTools = make([]string, 0, len(tools))
		for _, tool := range tools {
			name := string(tool.Type)
			if tool.Function != nil && tool.Function.Name != "" {
				name = tool.Function.Name
			}
			allTools = append(allTools, name)
			if tool.Type == schemas.ChatToolTypeFunction {
				functionTools = append(functionTools, name)
			}
		}
		return allTools, functionTools
	}

	responsesReq := req.ResponsesRequest
	if responsesReq == nil {
		responsesReq = req.CountTokensRequest
	}
	if responsesReq != nil && responsesReq.Params != nil {
		tools := responsesReq.Params.Tools
		model := responsesReq.Model
		hasWebSearchOrFetch := false
		for _, tool := range tools {
			if tool.Type == schemas.ResponsesToolTypeWebSearch ||
				tool.Type == schemas.ResponsesToolTypeWebSearchPreview ||
				tool.Type == schemas.ResponsesToolTypeWebFetch {
				hasWebSearchOrFetch = true
				break
			}
		}
		anthropicDropsCodeExec := anthropicWebToolsSupplyCodeExecution(model, tools)

		allTools = make([]string, 0, len(tools))
		functionTools = make([]string, 0, len(tools))
		for _, tool := range tools {
			name := string(tool.Type)
			if tool.Name != nil && *tool.Name != "" {
				name = *tool.Name
			}
			if tool.Type == schemas.ResponsesToolTypeFunction {
				functionTools = append(functionTools, name)
				allTools = append(allTools, name)
				continue
			}
			if responsesNativeToolDroppedByProvider(tool.Type, baseProvider, model, chatOnly, hasWebSearchOrFetch, anthropicDropsCodeExec) {
				continue
			}
			allTools = append(allTools, name)
		}
		return allTools, functionTools
	}

	return nil, nil
}

// anthropicWebToolsSupplyCodeExecution mirrors Bifrost's Anthropic Responses
// tool conversion: only the 2026 dynamic-filtering web_search / web_fetch
// versions auto-inject code_execution and therefore cause Bifrost to omit an
// explicit code_interpreter tool.
func anthropicWebToolsSupplyCodeExecution(model string, tools []schemas.ResponsesTool) bool {
	is46 := strings.Contains(model, "4.6") || strings.Contains(model, "4-6")
	dynamicWebSearch := is46 || anthropic.IsOpus47Plus(model) || anthropic.IsSonnet5Plus(model) || anthropic.IsFableFamily(model)

	for _, tool := range tools {
		switch tool.Type {
		case schemas.ResponsesToolTypeWebSearch, schemas.ResponsesToolTypeWebSearchPreview:
			if tool.ResponsesToolWebSearch != nil && tool.ResponsesToolWebSearch.Version != nil && *tool.ResponsesToolWebSearch.Version != "" {
				if *tool.ResponsesToolWebSearch.Version != string(anthropic.AnthropicToolTypeWebSearch20250305) {
					return true
				}
				continue
			}
			if dynamicWebSearch {
				return true
			}
		case schemas.ResponsesToolTypeWebFetch:
			if tool.ResponsesToolWebFetch != nil {
				if tool.ResponsesToolWebFetch.Version != nil && *tool.ResponsesToolWebFetch.Version != "" {
					if *tool.ResponsesToolWebFetch.Version != string(anthropic.AnthropicToolTypeWebFetch20250910) {
						return true
					}
					continue
				}
				if tool.ResponseInclusion != nil || tool.UseCache != nil {
					return true
				}
			}
			if is46 {
				return true
			}
		}
	}
	return false
}

// responsesNativeToolDroppedByProvider mirrors Bifrost's provider-specific
// native-tool drops when converting ResponsesParameters.Tools onto the wire.
func responsesNativeToolDroppedByProvider(
	toolType schemas.ResponsesToolType,
	baseProvider schemas.ModelProvider,
	model string,
	chatOnly bool,
	hasWebSearchOrFetch bool,
	anthropicDropsCodeExec bool,
) bool {
	if chatOnly {
		return true
	}
	switch baseProvider {
	case schemas.Anthropic:
		return toolType == schemas.ResponsesToolTypeCodeInterpreter && anthropicDropsCodeExec
	case schemas.Vertex:
		return schemas.IsAnthropicModelFamily(nil, model) && toolType == schemas.ResponsesToolTypeCodeInterpreter && hasWebSearchOrFetch
	case schemas.OpenAI, schemas.Azure:
		return toolType == schemas.ResponsesToolTypeWebFetch
	case schemas.Bedrock:
		if toolType == schemas.ResponsesToolTypeWebFetch {
			return true
		}
		if !schemas.IsNova2Model(model) &&
			(toolType == schemas.ResponsesToolTypeWebSearch ||
				toolType == schemas.ResponsesToolTypeWebSearchPreview ||
				toolType == schemas.ResponsesToolTypeCodeInterpreter) {
			return true
		}
		return false
	case schemas.Mistral, schemas.Cohere:
		return true
	default:
		return false
	}
}

// logProviderToolRejection resolves a tool index mentioned in bifrostErr back
// to the tool name actually sent on that attempt and writes it to the server
// log only. It never alters the error returned to callers or recorded on spans.
func logProviderToolRejection(
	ctx *schemas.BifrostContext,
	bifrostErr *schemas.BifrostError,
	logError func(msg string, keyValuePairs ...any),
	fallback schemas.Logger,
) {
	if ctx == nil || bifrostErr == nil {
		return
	}
	idx, functionOnly, ok := parseProviderToolIndex(describeBifrostError(bifrostErr).message)
	if !ok {
		return
	}

	slot, ok := ctx.Value(sentToolsKey{}).(*atomic.Pointer[sentToolsSnapshot])
	if !ok || slot == nil {
		return
	}
	snap := slot.Load()
	if snap == nil {
		return
	}

	tools := snap.allTools
	if functionOnly {
		tools = snap.functionTools
	}
	toolName := "<out_of_range>"
	if idx >= 0 && idx < len(tools) {
		toolName = tools[idx]
	}

	if logError != nil {
		logError("Provider rejected tool definition",
			"provider", string(snap.provider),
			"model", snap.model,
			"tool_index", idx,
			"tool_name", toolName,
			"tool_count", len(tools),
		)
		return
	}
	if fallback != nil {
		fallback.Error("Provider rejected tool definition: provider=%s model=%s tool_index=%d tool_name=%s tool_count=%d",
			string(snap.provider), snap.model, idx, toolName, len(tools))
	}
}
