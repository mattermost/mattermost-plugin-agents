// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import "strings"

// RealtimeTranscriptionModels are the transcription models whose realtime
// session settings dictation knows. Names match by prefix, so dated
// snapshots and Azure deployments named after their model match too.
var RealtimeTranscriptionModels = []string{"gpt-live-transcribe", "gpt-realtime-whisper", "gpt-transcribe", "gpt-4o-transcribe", "gpt-4o-mini-transcribe"}

// IsRealtimeTranscriptionModel reports whether name is, or is named after,
// one of RealtimeTranscriptionModels.
func IsRealtimeTranscriptionModel(name string) bool {
	for _, model := range RealtimeTranscriptionModels {
		if strings.HasPrefix(name, model) {
			return true
		}
	}
	return false
}
