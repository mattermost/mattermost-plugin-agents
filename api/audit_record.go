// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"context"

	"go.opentelemetry.io/otel/trace"

	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

// NewAuditRecord starts the audit record of one state-changing operation,
// from a REST route or an in-process MCP tool. It starts as a failure; the
// caller marks it successful or adds the error status before recording it.
// The record carries the trace ID of ctx's span so an auditor can pivot from
// the record to the full trace.
func NewAuditRecord(ctx context.Context, event, userID, path string, pluginCtx *plugin.Context) *model.AuditRecord {
	if pluginCtx == nil {
		pluginCtx = &plugin.Context{}
	}
	rec := plugin.MakeAuditRecordWithContext(event, model.AuditStatusFail, pluginCtx, userID, path)
	if sc := trace.SpanFromContext(ctx).SpanContext(); sc.HasTraceID() {
		rec.AddMeta(audit.MetaTraceID, sc.TraceID().String())
	}
	return rec
}
