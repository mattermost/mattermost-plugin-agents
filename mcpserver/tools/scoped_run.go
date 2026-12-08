// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"

	"github.com/mattermost/mattermost-plugin-agents/v2/scopedsession"
	"github.com/mattermost/mattermost/server/public/model"
)

// runsScoped reports whether the call runs under a scoped session. Scoped
// sessions cannot list the bot's own memberships, so tools that look things up
// by name search by name instead. A scope that cannot be read counts as scoped.
func runsScoped(ctx context.Context) bool {
	scope, err := scopedsession.ScopeFromContext(ctx)
	return scope != nil || err != nil
}

// channelsOnTeam lists the channels of teamID the caller can see: its own
// channels there, or for a scoped run the in-scope channels on the team.
func channelsOnTeam(ctx context.Context, client *model.Client4, teamID string) ([]*model.Channel, error) {
	if runsScoped(ctx) {
		return searchScopedChannels(ctx, client, model.ChannelSearch{TeamIds: []string{teamID}})
	}

	user, _, err := client.GetMe(ctx, "")
	if err != nil {
		return nil, err
	}
	channels, _, err := client.GetChannelsForTeamForUser(ctx, teamID, user.Id, false, "")
	return channels, err
}

const (
	scopedSearchPageSize = 200
	scopedSearchMaxPages = 25
)

// searchScopedChannels returns every in-scope channel matching search. The
// server answers an unpaged search with its first 50 matches, so a lookup by
// name would miss a channel beyond them. It reads pages until one adds
// nothing new, whatever page size the server settles on.
func searchScopedChannels(ctx context.Context, client *model.Client4, search model.ChannelSearch) ([]*model.Channel, error) {
	var channels []*model.Channel
	seen := map[string]bool{}
	perPage := scopedSearchPageSize
	for page := range scopedSearchMaxPages {
		search.Page, search.PerPage = &page, &perPage
		found, _, err := client.SearchAllChannelsForUserWithOpts(ctx, &search)
		if err != nil {
			return nil, err
		}
		added := false
		for i := range found {
			if !seen[found[i].Id] {
				seen[found[i].Id] = true
				channels = append(channels, &found[i].Channel)
				added = true
			}
		}
		if !added {
			break
		}
	}
	return channels, nil
}

// notFoundChannelHint is the lookup suggestion for a channel that was not found.
func notFoundChannelHint(ctx context.Context) string {
	if runsScoped(ctx) {
		return "Call search_channels or list_team_channels to find channels you can read"
	}
	return "Call get_user_channels to list all channels you have access to"
}

func notFoundTeamHint(ctx context.Context) string {
	if runsScoped(ctx) {
		return "Call search_teams to find teams you can read"
	}
	return "Call get_user_channels to list all channels (includes team info) you have access to"
}
