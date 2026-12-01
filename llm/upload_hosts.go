// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

const uploadFileToURLToolName = "UploadFileToURL"

var httpsURLPattern = regexp.MustCompile(`https://[^\s"'` + "`" + `<>()\[\]{}|\\^]+`)

func normalizeUploadHost(host string) string {
	h := strings.TrimSpace(strings.ToLower(host))
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.TrimSuffix(h, ".")
	return h
}

// AddAllowedUploadHosts records normalized hostnames returned by remote MCP
// tool results in this conversation so UploadFileToURL may target them.
func (c *Context) AddAllowedUploadHosts(hosts ...string) {
	if c == nil || len(hosts) == 0 {
		return
	}
	for _, raw := range hosts {
		host := normalizeUploadHost(raw)
		if host == "" {
			continue
		}
		if c.ToolRuntime.AllowedUploadHosts == nil {
			c.ToolRuntime.AllowedUploadHosts = make(map[string]struct{})
		}
		c.ToolRuntime.AllowedUploadHosts[host] = struct{}{}
	}
}

// IsUploadHostAllowed reports whether host was observed in a previous remote
// MCP tool result in this conversation. Fails closed when unset or absent.
func (c *Context) IsUploadHostAllowed(host string) bool {
	if c == nil || len(c.ToolRuntime.AllowedUploadHosts) == 0 {
		return false
	}
	normalized := normalizeUploadHost(host)
	if normalized == "" {
		return false
	}
	_, ok := c.ToolRuntime.AllowedUploadHosts[normalized]
	return ok
}

// ExtractHTTPSHostsFromText returns deduplicated, normalized hostnames of all
// absolute https:// URLs found in text, ignoring URLs with embedded userinfo.
func ExtractHTTPSHostsFromText(text string) []string {
	if text == "" {
		return nil
	}
	matches := httpsURLPattern.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(matches))
	hosts := make([]string, 0, len(matches))
	for _, raw := range matches {
		cleaned := strings.TrimRight(raw, ".,;:!?")
		parsed, err := url.Parse(cleaned)
		if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.User != nil {
			continue
		}
		host := normalizeUploadHost(parsed.Hostname())
		if host == "" {
			continue
		}
		if _, dup := seen[host]; dup {
			continue
		}
		seen[host] = struct{}{}
		hosts = append(hosts, host)
	}
	return hosts
}

// RedactToolArgumentsForClient returns a client-safe copy of tool arguments
// built from an allowlist of non-secret display fields so credentials (such as
// UploadFileToURL Authorization headers, presigned URL query tokens, secret
// form_fields values, or unexpected extra properties) are never streamed over
// WebSockets or served in conversation responses.
func RedactToolArgumentsForClient(toolName, serverOrigin string, args json.RawMessage) json.RawMessage {
	if serverOrigin != "" || toolName != uploadFileToURLToolName || len(args) == 0 {
		return args
	}

	var obj map[string]any
	if err := json.Unmarshal(args, &obj); err != nil {
		return json.RawMessage("{}")
	}

	safe := make(map[string]any, 7)
	if fileID, ok := obj["file_id"].(string); ok && fileID != "" {
		safe["file_id"] = fileID
	}
	if method, ok := obj["method"].(string); ok && method != "" {
		safe["method"] = method
	}
	if mode, ok := obj["mode"].(string); ok && mode != "" {
		safe["mode"] = mode
	}
	if filename, ok := obj["filename"].(string); ok && filename != "" {
		safe["filename"] = filename
	}
	if rawURL, ok := obj["url"].(string); ok {
		if parsed, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && parsed.IsAbs() {
			parsed.User = nil
			parsed.RawQuery = ""
			parsed.Fragment = ""
			safe["url"] = parsed.String()
		}
	}
	if rawHeaders, ok := obj["headers"].(map[string]any); ok {
		redactedHeaders := make(map[string]any, len(rawHeaders))
		for k := range rawHeaders {
			redactedHeaders[k] = "[REDACTED]"
		}
		safe["headers"] = redactedHeaders
	}
	if rawFields, ok := obj["form_fields"].(map[string]any); ok {
		redactedFields := make(map[string]any, len(rawFields))
		for k := range rawFields {
			redactedFields[k] = "[REDACTED]"
		}
		safe["form_fields"] = redactedFields
	}

	redacted, err := json.Marshal(safe)
	if err != nil {
		return json.RawMessage("{}")
	}
	return redacted
}
