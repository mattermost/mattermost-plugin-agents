// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

const uploadFileToURLToolName = "UploadFileToURL"

var allowedUploadArgKeys = map[string]struct{}{
	"file_id":     {},
	"url":         {},
	"method":      {},
	"mode":        {},
	"form_field":  {},
	"form_fields": {},
	"headers":     {},
	"filename":    {},
}

// ParseStrictUploadArguments validates that raw is a single JSON object whose
// top-level keys are all canonical lowercase UploadFileToURL schema keys with
// no unknown keys and no exact or case-insensitive duplicate keys. Both client
// redaction and server-side execution share this check so the approval card and
// executor always bind to the exact same file_id and url.
func ParseStrictUploadArguments(raw json.RawMessage) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("invalid JSON arguments: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, errors.New("arguments must be a JSON object")
	}

	fields := make(map[string]json.RawMessage)
	seenFolded := make(map[string]struct{})
	for dec.More() {
		keyTok, keyErr := dec.Token()
		if keyErr != nil {
			return nil, fmt.Errorf("invalid argument key: %w", keyErr)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("argument key must be a string")
		}
		folded := strings.ToLower(key)
		if _, dup := seenFolded[folded]; dup {
			return nil, fmt.Errorf("duplicate argument key %q", key)
		}
		seenFolded[folded] = struct{}{}
		if _, allowed := allowedUploadArgKeys[key]; !allowed {
			return nil, fmt.Errorf("unsupported argument key %q", key)
		}
		var val json.RawMessage
		if valErr := dec.Decode(&val); valErr != nil {
			return nil, fmt.Errorf("invalid value for %q: %w", key, valErr)
		}
		fields[key] = val
	}

	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return nil, errors.New("unterminated JSON object")
	}
	if _, trailErr := dec.Token(); !errors.Is(trailErr, io.EOF) {
		return nil, errors.New("unexpected trailing data after JSON object")
	}
	return fields, nil
}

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

	strictFields, err := ParseStrictUploadArguments(args)
	if err != nil {
		return json.RawMessage("{}")
	}

	safe := make(map[string]any, 7)
	decodeString := func(key string) (string, bool) {
		raw, ok := strictFields[key]
		if !ok {
			return "", false
		}
		var s string
		if json.Unmarshal(raw, &s) != nil || s == "" {
			return "", false
		}
		return s, true
	}

	if fileID, ok := decodeString("file_id"); ok {
		safe["file_id"] = fileID
	}
	if method, ok := decodeString("method"); ok {
		safe["method"] = method
	}
	if mode, ok := decodeString("mode"); ok {
		safe["mode"] = mode
	}
	if filename, ok := decodeString("filename"); ok {
		safe["filename"] = filename
	}
	if rawURL, ok := decodeString("url"); ok {
		if parsed, parseErr := url.Parse(strings.TrimSpace(rawURL)); parseErr == nil &&
			strings.EqualFold(parsed.Scheme, "https") &&
			parsed.Opaque == "" &&
			parsed.Host != "" {
			parsed.User = nil
			parsed.RawQuery = ""
			parsed.Fragment = ""
			safe["url"] = parsed.String()
		}
	}
	if rawHeaders, ok := strictFields["headers"]; ok {
		var hdrs map[string]any
		if json.Unmarshal(rawHeaders, &hdrs) == nil && hdrs != nil {
			redactedHeaders := make(map[string]any, len(hdrs))
			for k := range hdrs {
				redactedHeaders[k] = "[REDACTED]"
			}
			safe["headers"] = redactedHeaders
		}
	}
	if rawFields, ok := strictFields["form_fields"]; ok {
		var flds map[string]any
		if json.Unmarshal(rawFields, &flds) == nil && flds != nil {
			redactedFields := make(map[string]any, len(flds))
			for k := range flds {
				redactedFields[k] = "[REDACTED]"
			}
			safe["form_fields"] = redactedFields
		}
	}

	redacted, err := json.Marshal(safe)
	if err != nil {
		return json.RawMessage("{}")
	}
	return redacted
}
