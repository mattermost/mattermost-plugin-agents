// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/maximhq/bifrost/core/schemas"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
)

// providerError logs detailed failed fallback hop errors server-side and
// returns the sanitized error recorded on span.
func (b *LLM) providerError(ctx *schemas.BifrostContext, span trace.Span, prefix string, bifrostErr *schemas.BifrostError) error {
	if bifrostErr == nil || !bifrostErr.ExtraFields.RoutingInfo.IsFallback {
		logFallbackErrors(ctx, b.errorLogger, b.redactionKeys()...)
	}
	return providerError(ctx, span, prefix, bifrostErr, b.redactionKeys()...)
}

// providerError converts the error a request on ctx returned into the error
// returned to callers, with redactKeys scrubbed, and records it on span when
// span is non-nil. When Bifrost returns the primary's error after every
// fallback hop failed, only sanitized fallback error classes/status codes are
// appended so raw upstream fallback response bodies never reach callers or
// traces; detailed fallback errors are logged server-side via logFallbackErrors.
func providerError(ctx *schemas.BifrostContext, span trace.Span, prefix string, bifrostErr *schemas.BifrostError, redactKeys ...string) error {
	details := describeBifrostError(upstreamError(ctx, bifrostErr))
	msg := fmt.Sprintf("%s: %s", prefix, details)
	if bifrostErr == nil || !bifrostErr.ExtraFields.RoutingInfo.IsFallback {
		if fallbackSummary := formatFallbackErrors(ctx); fallbackSummary != "" {
			msg += "; " + fallbackSummary
		}
	}
	err := llm.SanitizeProviderError(errors.New(msg), redactKeys...)
	if span != nil {
		span.SetAttributes(details.attributes()...)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

// attemptErrorKey holds the *attemptErrorTracker for a request on ctx.
type attemptErrorKey struct{}

type fallbackAttemptError struct {
	provider string
	model    string
	err      *schemas.BifrostError
}

type attemptErrorTracker struct {
	mu        sync.Mutex
	primary   *schemas.BifrostError
	fallbacks map[int]fallbackAttemptError
}

// trackAttemptErrors makes the tracer and PostLLMHook record each failed
// attempt's error on ctx, for providerError. Call it on every request context.
func trackAttemptErrors(ctx *schemas.BifrostContext) {
	ctx.SetValue(attemptErrorKey{}, &attemptErrorTracker{})
}

func recordAttemptError(ctx *schemas.BifrostContext, bifrostErr *schemas.BifrostError) {
	if ctx == nil || bifrostErr == nil {
		return
	}
	tracker, ok := ctx.Value(attemptErrorKey{}).(*attemptErrorTracker)
	if !ok || tracker == nil {
		return
	}

	index, _ := ctx.Value(schemas.BifrostContextKeyFallbackIndex).(int)
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if index <= 0 {
		// Bifrost returns the primary's error once every fallback has failed,
		// so only the primary's attempts may stand in for it.
		tracker.primary = bifrostErr
		return
	}

	provider, model := attemptProviderAndModel(ctx, bifrostErr)
	if tracker.fallbacks == nil {
		tracker.fallbacks = make(map[int]fallbackAttemptError)
	}
	prev, hadPrev := tracker.fallbacks[index]
	// Preserve the provider's own upstream error over Bifrost's synthetic
	// credentials-exhausted wrapper for the same fallback hop, while still
	// filling in routing metadata that only arrives by PostLLMHook.
	if hadPrev && prev.err != nil && bifrostErr.ExtraFields.ErrorType == schemas.ErrorTypeProviderCredentialsExhausted {
		if prev.provider == "" {
			prev.provider = provider
		}
		if prev.model == "" {
			prev.model = model
		}
		tracker.fallbacks[index] = prev
		return
	}
	if provider == "" {
		provider = prev.provider
	}
	if model == "" {
		model = prev.model
	}
	tracker.fallbacks[index] = fallbackAttemptError{
		provider: provider,
		model:    model,
		err:      bifrostErr,
	}
}

func attemptProviderAndModel(ctx *schemas.BifrostContext, bifrostErr *schemas.BifrostError) (provider, model string) {
	if bifrostErr != nil {
		provider = string(bifrostErr.ExtraFields.RoutingInfo.Provider)
		model = bifrostErr.ExtraFields.RoutingInfo.Model
	}
	if (provider == "" || model == "") && ctx != nil {
		if ri, ok := ctx.Value(schemas.BifrostContextKeyRoutingInfo).(schemas.RoutingInfo); ok {
			provider = cmp.Or(provider, string(ri.Provider))
			model = cmp.Or(model, ri.Model)
		}
	}
	return provider, model
}

type fallbackErrorEntry struct {
	index    int
	provider string
	model    string
	details  bifrostErrorDetails
}

func collectFallbackErrors(ctx *schemas.BifrostContext) []fallbackErrorEntry {
	if ctx == nil {
		return nil
	}
	tracker, ok := ctx.Value(attemptErrorKey{}).(*attemptErrorTracker)
	if !ok || tracker == nil {
		return nil
	}

	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	if len(tracker.fallbacks) == 0 {
		return nil
	}
	entries := make([]fallbackErrorEntry, 0, len(tracker.fallbacks))
	for _, idx := range slices.Sorted(maps.Keys(tracker.fallbacks)) {
		hop := tracker.fallbacks[idx]
		if hop.err == nil {
			continue
		}
		errCopy := *hop.err
		if errCopy.ExtraFields.RoutingInfo.Provider == "" && hop.provider != "" {
			errCopy.ExtraFields.RoutingInfo.Provider = schemas.ModelProvider(hop.provider)
		}
		entries = append(entries, fallbackErrorEntry{
			index:    idx,
			provider: hop.provider,
			model:    hop.model,
			details:  describeBifrostError(&errCopy),
		})
	}
	return entries
}

// formatFallbackErrors formats failed fallback hops using only sanitized error
// metadata (status, type, code, provider, model) — never raw upstream messages
// — so returned errors and spans cannot leak upstream response bodies.
func formatFallbackErrors(ctx *schemas.BifrostContext) string {
	entries := collectFallbackErrors(ctx)
	if len(entries) == 0 {
		return ""
	}
	parts := make([]string, 0, len(entries))
	for _, entry := range entries {
		label := fmt.Sprintf("fallback %d", entry.index)
		switch {
		case entry.provider != "" && entry.model != "":
			label = fmt.Sprintf("fallback %d (%s/%s)", entry.index, entry.provider, entry.model)
		case entry.provider != "":
			label = fmt.Sprintf("fallback %d (%s)", entry.index, entry.provider)
		case entry.model != "":
			label = fmt.Sprintf("fallback %d (%s)", entry.index, entry.model)
		}
		parts = append(parts, fmt.Sprintf("%s: %s", label, entry.details.summary()))
	}
	return strings.Join(parts, "; ")
}

// logFallbackErrors writes each failed fallback hop's detailed, key-redacted
// error to the server-side error logger when one is configured.
func logFallbackErrors(ctx *schemas.BifrostContext, logError func(msg string, keyValuePairs ...any), redactKeys ...string) {
	if logError == nil {
		return
	}
	for _, entry := range collectFallbackErrors(ctx) {
		sanitized := llm.SanitizeProviderErrorMessage(entry.details.String(), redactKeys...)
		logError("Fallback LLM attempt failed",
			"fallback_index", entry.index,
			"provider", entry.provider,
			"model", entry.model,
			"error", sanitized,
		)
	}
}

// upstreamError returns the provider's own error in place of the synthetic
// credentials-exhausted error Bifrost returns once every key of a provider has
// failed permanently. Each service registers a single key, so that error only
// hides the provider's message (an invalid key, exhausted quota) that the
// admin needs to act on.
func upstreamError(ctx *schemas.BifrostContext, bifrostErr *schemas.BifrostError) *schemas.BifrostError {
	if bifrostErr == nil || bifrostErr.ExtraFields.ErrorType != schemas.ErrorTypeProviderCredentialsExhausted {
		return bifrostErr
	}
	var last *schemas.BifrostError
	if ctx != nil {
		if tracker, ok := ctx.Value(attemptErrorKey{}).(*attemptErrorTracker); ok && tracker != nil {
			tracker.mu.Lock()
			last = tracker.primary
			tracker.mu.Unlock()
		}
	}
	if last == nil {
		return bifrostErr
	}
	upstream := *last
	if upstream.ExtraFields.RoutingInfo.Provider == "" {
		upstream.ExtraFields.RoutingInfo.Provider = bifrostErr.ExtraFields.RoutingInfo.Provider
	}
	return &upstream
}

type bifrostErrorDetails struct {
	message        string
	status         *int
	typ            string
	code           string
	provider       string
	isBifrostError bool
}

// describeBifrostError falls back to the wrapped Go error because
// Error.Message is blank on transport and cancellation paths.
func describeBifrostError(bifrostErr *schemas.BifrostError) bifrostErrorDetails {
	if bifrostErr == nil {
		return bifrostErrorDetails{message: "<nil bifrost error>"}
	}

	details := bifrostErrorDetails{
		status:         bifrostErr.StatusCode,
		provider:       string(bifrostErr.ExtraFields.RoutingInfo.Provider),
		isBifrostError: bifrostErr.IsBifrostError,
	}
	var errorType string
	if bifrostErr.Error != nil {
		details.message = strings.TrimSpace(bifrostErr.Error.Message)
		if details.message == "" && bifrostErr.Error.Error != nil {
			details.message = strings.TrimSpace(bifrostErr.Error.Error.Error())
		}
		errorType = derefString(bifrostErr.Error.Type)
		details.code = derefString(bifrostErr.Error.Code)
	}
	details.message = cmp.Or(details.message, "empty bifrost error")
	details.typ = cmp.Or(errorType, derefString(bifrostErr.Type))
	return details
}

func (d bifrostErrorDetails) metadataParts() []string {
	var parts []string
	if d.status != nil {
		parts = append(parts, fmt.Sprintf("status=%d", *d.status))
	}
	if d.typ != "" {
		parts = append(parts, "type="+d.typ)
	}
	if d.code != "" {
		parts = append(parts, "code="+d.code)
	}
	if d.provider != "" {
		parts = append(parts, "provider="+d.provider)
	}
	return parts
}

func (d bifrostErrorDetails) String() string {
	parts := d.metadataParts()
	if len(parts) == 0 {
		return d.message
	}
	return d.message + " (" + strings.Join(parts, " ") + ")"
}

// summary returns only the sanitized error metadata (status, type, code,
// provider) without the upstream error message.
func (d bifrostErrorDetails) summary() string {
	parts := d.metadataParts()
	if len(parts) == 0 {
		return "request failed"
	}
	return strings.Join(parts, " ")
}

func (d bifrostErrorDetails) attributes() []attribute.KeyValue {
	attrs := []attribute.KeyValue{telemetry.LLMBifrostIsBifrostErr.Bool(d.isBifrostError)}
	if d.status != nil {
		attrs = append(attrs, telemetry.LLMBifrostStatusCode.Int(*d.status))
	}
	if d.typ != "" {
		attrs = append(attrs, telemetry.LLMBifrostErrorType.String(d.typ))
	}
	if d.code != "" {
		attrs = append(attrs, telemetry.LLMBifrostErrorCode.String(d.code))
	}
	if d.provider != "" {
		attrs = append(attrs, telemetry.LLMBifrostErrorProvider.String(d.provider))
	}
	return attrs
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// recordReasoningSent attaches the outbound request's reasoning configuration
// to the current span. Pass nil when no reasoning block is attached.
func recordReasoningSent(span trace.Span, reasoning *schemas.ChatReasoning) {
	if reasoning == nil {
		recordReasoningSentAttrs(span, false, nil, nil)
		return
	}
	recordReasoningSentAttrs(span, true, reasoning.Effort, reasoning.MaxTokens)
}

// recordResponsesReasoningSent is the Responses-API counterpart to
// recordReasoningSent. The Responses parameter type is distinct from
// ChatReasoning so we need a sibling overload.
func recordResponsesReasoningSent(span trace.Span, reasoning *schemas.ResponsesParametersReasoning) {
	if reasoning == nil {
		recordReasoningSentAttrs(span, false, nil, nil)
		return
	}
	recordReasoningSentAttrs(span, true, reasoning.Effort, reasoning.MaxTokens)
}

// recordReasoningSentAttrs is the shared core of recordReasoningSent and
// recordResponsesReasoningSent; sent is false when no reasoning block is
// attached to the request.
func recordReasoningSentAttrs(span trace.Span, sent bool, effort *string, maxTokens *int) {
	if span == nil {
		return
	}
	if !sent {
		span.SetAttributes(telemetry.LLMReasoningSent.Bool(false))
		return
	}
	attrs := []attribute.KeyValue{telemetry.LLMReasoningSent.Bool(true)}
	if effort != nil {
		attrs = append(attrs, telemetry.LLMReasoningEffort.String(*effort))
	}
	if maxTokens != nil {
		attrs = append(attrs, telemetry.LLMReasoningMaxTokens.Int(*maxTokens))
	}
	span.SetAttributes(attrs...)
}
