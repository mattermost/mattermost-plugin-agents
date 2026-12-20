// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/routines"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportRoutineResultTool(t *testing.T) {
	t.Run("success records outcome", func(t *testing.T) {
		holder := &routineResultHolder{}
		tool := newReportRoutineResultTool(holder)
		require.True(t, tool.AutoExecute)
		require.Equal(t, ReportRoutineResultToolName, tool.Name)

		msg, err := tool.Resolver(t.Context(), &llm.Context{}, func(v any) error {
			return json.Unmarshal([]byte(`{"status":"success"}`), v)
		})
		require.NoError(t, err)
		assert.Contains(t, msg, "success")
		require.NoError(t, holder.outcome())
	})

	t.Run("failed requires reason", func(t *testing.T) {
		holder := &routineResultHolder{}
		tool := newReportRoutineResultTool(holder)
		_, err := tool.Resolver(t.Context(), &llm.Context{}, func(v any) error {
			return json.Unmarshal([]byte(`{"status":"failed"}`), v)
		})
		require.Error(t, err)
		require.ErrorIs(t, holder.outcome(), ErrRoutineResultNotReported)
	})

	t.Run("failed with reason", func(t *testing.T) {
		holder := &routineResultHolder{}
		tool := newReportRoutineResultTool(holder)
		_, err := tool.Resolver(t.Context(), &llm.Context{}, func(v any) error {
			return json.Unmarshal([]byte(`{"status":"failed","reason":"calendar tool needs approval"}`), v)
		})
		require.NoError(t, err)
		out := holder.outcome()
		require.ErrorIs(t, out, ErrRoutineIncompleteGoal)
		assert.Contains(t, out.Error(), "calendar tool needs approval")
		assert.Contains(t, out.Error(), routines.SkipReasonIncompleteGoal)
	})

	t.Run("first report wins", func(t *testing.T) {
		holder := &routineResultHolder{}
		tool := newReportRoutineResultTool(holder)
		_, err := tool.Resolver(t.Context(), &llm.Context{}, func(v any) error {
			return json.Unmarshal([]byte(`{"status":"success"}`), v)
		})
		require.NoError(t, err)
		_, err = tool.Resolver(t.Context(), &llm.Context{}, func(v any) error {
			return json.Unmarshal([]byte(`{"status":"failed","reason":"ignored"}`), v)
		})
		require.NoError(t, err)
		require.NoError(t, holder.outcome())
	})
}

func TestDrainRoutineStream(t *testing.T) {
	errCanceled := errors.New("canceled")
	tests := []struct {
		name    string
		events  []llm.TextStreamEvent
		open    bool
		cancel  bool
		wantErr error
	}{
		{
			name: "awaiting decision fails closed",
			events: []llm.TextStreamEvent{
				{
					Type: llm.EventTypeToolCallBatch,
					Value: llm.ToolCallBatch{
						Phase: llm.ToolCallPhaseAwaitingDecision,
						Calls: []llm.ToolCall{{ID: "1", Name: "ask_tool"}},
					},
				},
				{Type: llm.EventTypeEnd},
			},
			wantErr: ErrRoutineToolsNeedApproval,
		},
		{
			name: "end succeeds",
			events: []llm.TextStreamEvent{
				{Type: llm.EventTypeText, Value: "ok"},
				{Type: llm.EventTypeEnd},
			},
		},
		{
			name:    "canceled context stops a stream that never ends",
			open:    true,
			cancel:  true,
			wantErr: errCanceled,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch := make(chan llm.TextStreamEvent, len(tc.events))
			for _, ev := range tc.events {
				ch <- ev
			}
			if !tc.open {
				close(ch)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			if tc.cancel {
				cancel(errCanceled)
			}
			err := drainRoutineStream(ctx, &llm.TextStreamResult{Stream: ch})
			if tc.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.wantErr)
		})
	}
}
