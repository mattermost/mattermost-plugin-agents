// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTitleAppliesTheProviderWebSearchLicense pins that generating a new
// conversation's title, which happens for DMs at every license level, never
// lets the provider run its native web search below the license level for
// it: a provider may ignore a request to use no tools.
func TestTitleAppliesTheProviderWebSearchLicense(t *testing.T) {
	tests := []struct {
		name     string
		license  *model.License
		wantSkip bool
	}{
		{name: "unlicensed", wantSkip: true},
		{name: "Professional", license: &model.License{SkuShortName: model.LicenseShortSkuProfessional}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := setupInvariantEnv(t, policyBotConfig(), dmMakeTextStream("answer"))
			env.overrideLicense(tt.license)
			env.fakeLLM.titleDone = make(chan struct{}, 1)

			env.conversations.MessageHasBeenPosted(nil, dmMessage(env, "what is the weather"))

			select {
			case <-env.fakeLLM.titleDone:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the new conversation got no title")
			}
			env.fakeLLM.mu.Lock()
			defer env.fakeLLM.mu.Unlock()
			assert.Equal(t, tt.wantSkip, env.fakeLLM.titleCfg.SkipNativeWebSearch)
		})
	}
}
