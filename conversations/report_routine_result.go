// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/routines"
)

const (
	// ReportRoutineResultToolName is the built-in the model must call to close
	// a Routine turn with an explicit success or failure outcome.
	ReportRoutineResultToolName = "report_routine_result"

	reportRoutineResultDescription = "Report whether this Routine run fully completed its goal. " +
		"Call exactly once before ending: status success when the goal is done, or status failed " +
		"with a short reason when it is not (including when a needed tool is missing, disabled, " +
		"would require human approval, or a required notification could not be delivered to an unambiguous recipient). " +
		"Do not invent tool results."
)

// ErrRoutineIncompleteGoal is returned when the model reports failure or omits
// report_routine_result. The error string embeds routines.SkipReasonIncompleteGoal
// (or a detail after it) so the scheduler can map it to StatusFailed.
var ErrRoutineIncompleteGoal = fmt.Errorf("%s", routines.SkipReasonIncompleteGoal)

// ErrRoutineResultNotReported is returned when the stream ends without a
// report_routine_result call.
var ErrRoutineResultNotReported = fmt.Errorf("%s", routines.SkipReasonResultNotReported)

type reportRoutineResultArgs struct {
	Status string `json:"status" jsonschema_description:"success if the Routine goal was fully completed; failed if it could not be completed."`
	Reason string `json:"reason" jsonschema_description:"Required when status is failed. Short explanation of what blocked completion."`
}

// routineResultHolder records the model's report_routine_result call for the
// turn. Safe for concurrent resolvers.
type routineResultHolder struct {
	mu       sync.Mutex
	reported bool
	success  bool
	reason   string
}

func (h *routineResultHolder) record(success bool, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.reported {
		return
	}
	h.reported = true
	h.success = success
	h.reason = strings.TrimSpace(reason)
}

// outcome returns nil on reported success, or a fail-closed error otherwise.
func (h *routineResultHolder) outcome() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.reported {
		return ErrRoutineResultNotReported
	}
	if h.success {
		return nil
	}
	return incompleteGoalError(h.reason)
}

func incompleteGoalError(reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ErrRoutineIncompleteGoal
	}
	return fmt.Errorf("%w: %s", ErrRoutineIncompleteGoal, reason)
}

func newReportRoutineResultTool(holder *routineResultHolder) llm.Tool {
	return llm.Tool{
		Name:        ReportRoutineResultToolName,
		Description: reportRoutineResultDescription,
		Schema:      llm.NewJSONSchemaFromStruct[reportRoutineResultArgs](),
		AutoExecute: true,
		Resolver: func(_ context.Context, _ *llm.Context, argsGetter llm.ToolArgumentGetter) (string, error) {
			var args reportRoutineResultArgs
			if err := argsGetter(&args); err != nil {
				return "invalid parameters to function", fmt.Errorf("failed to get arguments for report_routine_result: %w", err)
			}
			status := strings.ToLower(strings.TrimSpace(args.Status))
			switch status {
			case "success":
				holder.record(true, "")
				return "Recorded Routine result: success. Wrap up; do not call this tool again.", nil
			case "failed":
				reason := strings.TrimSpace(args.Reason)
				if reason == "" {
					return "reason is required when status is failed", fmt.Errorf("report_routine_result failed status requires a reason")
				}
				holder.record(false, reason)
				return "Recorded Routine result: failed. Wrap up; do not call this tool again.", nil
			default:
				return "status must be success or failed", fmt.Errorf("report_routine_result status must be success or failed")
			}
		},
	}
}
