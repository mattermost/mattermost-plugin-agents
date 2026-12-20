// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/routines"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type routineTestConfig struct {
	enabled bool
}

func (c routineTestConfig) EnableChannelMentionToolCalling() bool { return false }
func (c routineTestConfig) AllowNativeWebSearchInChannels() bool  { return false }
func (c routineTestConfig) EnableAmbientAutoReply() bool          { return false }
func (c routineTestConfig) EnableRoutines() bool                  { return c.enabled }
func (c routineTestConfig) MCP() mcp.Config                       { return mcp.Config{} }

type mapSkillLoader map[string]struct{ name, template string }

func (m mapSkillLoader) GetTemplate(id, _ string) (string, string, error) {
	s, ok := m[id]
	if !ok {
		return "", "", errors.New("missing")
	}
	return s.name, s.template, nil
}

func TestExpandRoutinePrompt(t *testing.T) {
	c := &Conversations{}
	r := routines.Routine{Prompt: "Do the thing", SkillIDs: nil}
	got, err := c.expandRoutinePrompt(r)
	require.NoError(t, err)
	assert.Equal(t, "Do the thing", got)

	r.SkillIDs = []string{"s1"}
	_, err = c.expandRoutinePrompt(r)
	require.ErrorIs(t, err, ErrRoutineSkillsMissing)

	c.skillTemplates = mapSkillLoader{
		"s1": {name: "Brief", template: "Use bullet points"},
		"s2": {name: "Tone", template: "Be concise"},
	}
	got, err = c.expandRoutinePrompt(routines.Routine{
		Prompt:   "Do the thing",
		SkillIDs: []string{"s1", "s2"},
	})
	require.NoError(t, err)
	assert.Contains(t, got, "Skill: Brief")
	assert.Contains(t, got, "Use bullet points")
	assert.Contains(t, got, "Skill: Tone")
	assert.Contains(t, got, "Do the thing")

	_, err = c.expandRoutinePrompt(routines.Routine{Prompt: "x", SkillIDs: []string{"missing"}})
	require.ErrorIs(t, err, ErrRoutineSkillsMissing)
}

func TestDMAutoRunKeepTool(t *testing.T) {
	checker := mapPolicyChecker{
		"https://mcp.example": {
			"search":   {policy: mcp.ToolPolicyAutoRunInDM, enabled: true},
			"delete":   {policy: mcp.ToolPolicyAsk, enabled: true},
			"disabled": {policy: mcp.ToolPolicyAutoRunInDM, enabled: false},
		},
	}

	tests := []struct {
		name string
		tool llm.Tool
		want bool
	}{
		{name: "meta search_tools", tool: llm.Tool{Name: mcp.SearchToolsName}, want: true},
		{name: "built-in auto execute", tool: llm.Tool{Name: "create_file", AutoExecute: true}, want: true},
		{name: "built-in without auto", tool: llm.Tool{Name: "create_file"}, want: false},
		{name: "auto_run_in_dm enabled", tool: llm.Tool{Name: "search", ServerOrigin: "https://mcp.example"}, want: true},
		{name: "ask filtered", tool: llm.Tool{Name: "delete", ServerOrigin: "https://mcp.example"}, want: false},
		{name: "disabled auto_run", tool: llm.Tool{Name: "disabled", ServerOrigin: "https://mcp.example"}, want: false},
		{name: "no origin", tool: llm.Tool{Name: "orphan"}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, dmAutoRunKeepTool(checker, tc.tool))
		})
	}
}

func TestNotifyRoutineOutcome(t *testing.T) {
	mockAPI := &plugintest.API{}
	mockAPI.On("GetLicense").Return(enterprisetest.LicenseFor(enterprise.LevelEnterprise)).Maybe()
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	client := pluginapi.NewClient(mockAPI, &plugintest.Driver{})
	license := enterprise.NewLicenseChecker(client)

	agentID := model.NewId()
	botUserID := model.NewId()
	deliveryUserID := model.NewId()
	botsService := bots.New(mockAPI, client, license, nil, nil, newPassthroughAccessChecker(), &http.Client{}, nil)
	botsService.SetBotsForTesting([]*bots.Bot{
		bots.NewBot(
			llm.BotConfig{ID: agentID, Name: "matty", BotUserID: botUserID},
			llm.ServiceConfig{},
			&model.Bot{UserId: botUserID, Username: "matty"},
			nil,
		),
	})

	mmClient := mocks.NewMockClient(t)
	mmClient.EXPECT().DM(deliveryUserID, botUserID, mock.MatchedBy(func(p *model.Post) bool {
		return p != nil && strings.Contains(p.Message, "failed") && strings.Contains(p.Message, "agent_unavailable")
	})).Return(nil).Once()

	c := &Conversations{bots: botsService, mmClient: mmClient}
	r := routines.Routine{
		ID:             model.NewId(),
		Title:          "Morning digest",
		AgentID:        agentID,
		DeliveryUserID: deliveryUserID,
	}
	c.NotifyRoutineOutcome(t.Context(), r, routines.StatusFailed, routines.SkipReasonAgentUnavailable)
	c.NotifyRoutineOutcome(t.Context(), r, routines.StatusSuccess, "")
}

func TestStartRoutineTurnEarlyReturns(t *testing.T) {
	mockAPI := &plugintest.API{}
	mockAPI.On("GetLicense").Return(enterprisetest.LicenseFor(enterprise.LevelEnterprise)).Maybe()
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("LogDebug", mock.Anything).Maybe()
	mockAPI.On("LogError", mock.Anything).Maybe()
	client := pluginapi.NewClient(mockAPI, &plugintest.Driver{})
	license := enterprise.NewLicenseChecker(client)

	base := routines.Routine{
		ID:             model.NewId(),
		AgentID:        model.NewId(),
		DeliveryMode:   routines.DeliveryModeDM,
		DeliveryUserID: model.NewId(),
		Prompt:         "hi",
	}

	t.Run("system disabled", func(t *testing.T) {
		c := &Conversations{configProvider: routineTestConfig{enabled: false}, licenseChecker: license}
		_, _, err := c.StartRoutineTurn(t.Context(), base, routines.TurnMeta{})
		require.ErrorIs(t, err, routines.ErrDisabled)
	})

	t.Run("channel deferred", func(t *testing.T) {
		c := &Conversations{configProvider: routineTestConfig{enabled: true}, licenseChecker: license}
		r := base
		r.DeliveryMode = routines.DeliveryChannel
		_, _, err := c.StartRoutineTurn(t.Context(), r, routines.TurnMeta{})
		require.ErrorIs(t, err, routines.ErrChannelDeferred)
	})

	t.Run("agent unavailable", func(t *testing.T) {
		botsService := bots.New(mockAPI, client, license, nil, nil, newPassthroughAccessChecker(), &http.Client{}, nil)
		botsService.SetBotsForTesting(nil)
		c := &Conversations{
			configProvider: routineTestConfig{enabled: true},
			licenseChecker: license,
			bots:           botsService,
		}
		_, _, err := c.StartRoutineTurn(t.Context(), base, routines.TurnMeta{})
		require.ErrorIs(t, err, ErrRoutineAgentUnavailable)
	})

	t.Run("resolves agent config id not bot user id", func(t *testing.T) {
		agentID := model.NewId()
		botUserID := model.NewId()
		botsService := bots.New(mockAPI, client, license, nil, nil, newPassthroughAccessChecker(), &http.Client{}, nil)
		botsService.SetBotsForTesting([]*bots.Bot{
			bots.NewBot(
				llm.BotConfig{ID: agentID, Name: "matty", BotUserID: botUserID},
				llm.ServiceConfig{},
				&model.Bot{UserId: botUserID, Username: "matty"},
				nil,
			),
		})
		mmClient := mocks.NewMockClient(t)
		mmClient.EXPECT().GetUser(base.DeliveryUserID).Return(nil, errors.New("missing")).Maybe()
		c := &Conversations{
			configProvider: routineTestConfig{enabled: true},
			licenseChecker: license,
			bots:           botsService,
			mmClient:       mmClient,
		}
		r := base
		r.AgentID = agentID
		// Agent resolves; fail later on missing delivery user.
		_, _, err := c.StartRoutineTurn(t.Context(), r, routines.TurnMeta{})
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrRoutineAgentUnavailable)
		require.ErrorIs(t, err, routines.ErrForbidden)
	})
}

func TestFormatRoutineScheduleContext(t *testing.T) {
	r := routines.Routine{Timezone: "America/Toronto"}
	got := formatRoutineScheduleContext(r, routines.TurnMeta{})
	assert.Contains(t, got, "Last successful run: never")
	assert.Contains(t, got, "Next scheduled run after this fire: none")
	assert.Contains(t, got, "Routine timezone: America/Toronto")
	assert.Contains(t, got, "authoritative")

	last := time.Date(2026, 3, 18, 14, 0, 0, 0, time.UTC).UnixMilli()
	next := time.Date(2026, 3, 19, 14, 0, 0, 0, time.UTC).UnixMilli()
	got = formatRoutineScheduleContext(r, routines.TurnMeta{LastSuccessfulRunAt: last, NextRunAt: next})
	assert.Contains(t, got, "2026-03-18T10:00:00-04:00") // EDT
	assert.Contains(t, got, "2026-03-19T10:00:00-04:00")
}

func TestGuardRoutineDMTool(t *testing.T) {
	actingUser := &model.User{Id: "user-acting-id-123456789012", Username: "sysadmin"}

	tests := []struct {
		name         string
		toolName     string
		unloaded     bool
		rawArgs      string
		wantErr      string
		wantOrigCall bool
	}{
		{
			name:     "rejects omitted username on loaded dm tool",
			toolName: "mattermost__dm",
			rawArgs:  `{"message":"hi"}`,
			wantErr:  "username is required",
		},
		{
			name:     "rejects whitespace username on unloaded dm tool",
			toolName: "mattermost__dm",
			unloaded: true,
			rawArgs:  `{"username":"  ","message":"hi"}`,
			wantErr:  "username is required",
		},
		{
			name:     "rejects self-DM by username",
			toolName: "mattermost__dm",
			rawArgs:  `{"username":"sysadmin","message":"hi"}`,
			wantErr:  "cannot send a routine DM to the acting user",
		},
		{
			name:     "rejects self-DM by @username case-insensitively",
			toolName: "mattermost__dm",
			rawArgs:  `{"username":"@SysAdmin","message":"hi"}`,
			wantErr:  "cannot send a routine DM to the acting user",
		},
		{
			name:     "rejects self-DM by user ID",
			toolName: "mattermost__dm",
			rawArgs:  `{"username":"user-acting-id-123456789012","message":"hi"}`,
			wantErr:  "cannot send a routine DM to the acting user",
		},
		{
			name:         "allows explicit different recipient",
			toolName:     "mattermost__dm",
			rawArgs:      `{"username":"alice","message":"hi"}`,
			wantOrigCall: true,
		},
		{
			name:         "leaves non-dm tools untouched",
			toolName:     "mattermost__create_post",
			rawArgs:      `{"message":"hi"}`,
			wantOrigCall: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			tool := llm.Tool{
				Name: tc.toolName,
				Resolver: func(_ context.Context, _ *llm.Context, _ llm.ToolArgumentGetter) (string, error) {
					called = true
					return "sent", nil
				},
			}
			store := llm.NewToolStore()
			if tc.unloaded {
				store.SetUnloadedMCPTools([]llm.Tool{tool})
			} else {
				store.AddTools([]llm.Tool{tool})
			}

			store.WrapTools(guardRoutineDMTool(actingUser))
			if tc.unloaded {
				loaded := store.LoadMCPTools([]string{tc.toolName})
				require.Len(t, loaded, 1)
			}

			gotTool := store.GetTool(tc.toolName)
			require.NotNil(t, gotTool)

			res, err := gotTool.Resolver(t.Context(), &llm.Context{}, func(v any) error {
				return json.Unmarshal([]byte(tc.rawArgs), v)
			})
			assert.Equal(t, tc.wantOrigCall, called)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "sent", res)
		})
	}
}
