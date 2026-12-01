// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import (
	"net/url"
	"regexp"
	"strings"
)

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
