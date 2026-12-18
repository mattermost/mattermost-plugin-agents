// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/files"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStampAIGenerated(t *testing.T) {
	botID := model.NewId()
	fallbackID := model.NewId()
	getMeID := model.NewId()

	// Server that stubs /api/v4/users/me for the GetMe fallback case.
	meServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v4/users/me" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"id": getMeID})
			return
		}
		http.NotFound(w, r)
	}))
	defer meServer.Close()

	tests := []struct {
		name             string
		trackAIGenerated bool
		mcpContext       *MCPToolContext
		fallbackUserID   string
		wantProp         any // nil means the prop must be absent
	}{
		{
			name:             "tracking disabled is a no-op",
			trackAIGenerated: false,
			mcpContext:       &MCPToolContext{BotUserID: botID},
			fallbackUserID:   fallbackID,
			wantProp:         nil,
		},
		{
			name:             "valid bot user id wins",
			trackAIGenerated: true,
			mcpContext:       &MCPToolContext{BotUserID: botID},
			fallbackUserID:   fallbackID,
			wantProp:         botID,
		},
		{
			name:             "invalid bot user id falls back to fallbackUserID",
			trackAIGenerated: true,
			mcpContext:       &MCPToolContext{BotUserID: "notanid"},
			fallbackUserID:   fallbackID,
			wantProp:         fallbackID,
		},
		{
			name:             "no bot or fallback falls back to GetMe",
			trackAIGenerated: true,
			mcpContext:       &MCPToolContext{Ctx: context.Background(), Client: newTestClient(meServer.URL)},
			fallbackUserID:   "",
			wantProp:         getMeID,
		},
		{
			name:             "no id available leaves prop absent without panic",
			trackAIGenerated: true,
			mcpContext:       &MCPToolContext{Ctx: context.Background(), Client: nil},
			fallbackUserID:   "",
			wantProp:         nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &MattermostToolProvider{trackAIGenerated: tt.trackAIGenerated, logger: &testLogger{t: t}}
			post := &model.Post{}

			require.NotPanics(t, func() {
				p.stampAIGenerated(post, tt.mcpContext, tt.fallbackUserID)
			})

			got := post.GetProp("ai_generated_by")
			if tt.wantProp == nil {
				assert.Nil(t, got, "ai_generated_by prop should be absent")
			} else {
				assert.Equal(t, tt.wantProp, got)
			}
		})
	}
}

// newTestReadPostServer builds an httptest server stubbing the endpoints
// toolReadPost touches. The thread endpoint returns the root post plus a
// sibling reply; the single-post endpoint returns only the root post. Which
// endpoint was hit is recorded on the returned *readPostHits.
func newTestReadPostServer(t *testing.T, rootID, channelID, teamID, userID string) (*httptest.Server, *readPostHits) {
	t.Helper()

	hits := &readPostHits{}
	siblingID := model.NewId()

	rootPost := &model.Post{Id: rootID, ChannelId: channelID, UserId: userID, Message: rootPostMessage}
	siblingPost := &model.Post{Id: siblingID, ChannelId: channelID, UserId: userID, RootId: rootID, Message: siblingPostMessage}

	mux := http.NewServeMux()

	// Thread endpoint: /api/v4/posts/{id}/thread
	mux.HandleFunc("/api/v4/posts/"+rootID+"/thread", func(w http.ResponseWriter, r *http.Request) {
		hits.thread = true
		postList := &model.PostList{
			Order: []string{rootID, siblingID},
			Posts: map[string]*model.Post{rootID: rootPost, siblingID: siblingPost},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(postList)
	})

	// Single-post endpoint: /api/v4/posts/{id}
	mux.HandleFunc("/api/v4/posts/"+rootID, func(w http.ResponseWriter, r *http.Request) {
		hits.single = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rootPost)
	})

	// Formatting stubs.
	mux.HandleFunc("/api/v4/channels/"+channelID, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.Channel{Id: channelID, TeamId: teamID, DisplayName: "Town Square"})
	})
	mux.HandleFunc("/api/v4/teams/"+teamID, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.Team{Id: teamID, DisplayName: "Core Team"})
	})
	mux.HandleFunc("/api/v4/users/"+userID, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.User{Id: userID, Username: "alice"})
	})

	return httptest.NewServer(mux), hits
}

type readPostHits struct {
	thread bool
	single bool
}

const (
	rootPostMessage    = "this is the root post"
	siblingPostMessage = "this is a thread reply sibling"
)

func TestReadPostIncludeThread(t *testing.T) {
	rootID := model.NewId()
	channelID := model.NewId()
	teamID := model.NewId()
	userID := model.NewId()

	tests := []struct {
		name          string
		includeThread *bool
		wantThreadHit bool
		wantSingleHit bool
	}{
		{
			name:          "nil includes the thread",
			includeThread: nil,
			wantThreadHit: true,
			wantSingleHit: false,
		},
		{
			name:          "true includes the thread",
			includeThread: new(true),
			wantThreadHit: true,
			wantSingleHit: false,
		},
		{
			name:          "false fetches only the single post",
			includeThread: new(false),
			wantThreadHit: false,
			wantSingleHit: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts, hits := newTestReadPostServer(t, rootID, channelID, teamID, userID)
			defer ts.Close()

			provider := newTestProvider(t, ts.URL)
			mcpCtx := &MCPToolContext{Ctx: context.Background(), Client: newTestClient(ts.URL)}

			result, err := provider.toolReadPost(mcpCtx, ReadPostArgs{PostID: rootID, IncludeThread: tt.includeThread})
			require.NoError(t, err)

			assert.Equal(t, tt.wantThreadHit, hits.thread, "thread endpoint hit")
			assert.Equal(t, tt.wantSingleHit, hits.single, "single-post endpoint hit")

			// The root post message is always present.
			assert.Contains(t, result, rootPostMessage)

			if tt.wantThreadHit {
				// The thread sibling must be included.
				assert.Contains(t, result, siblingPostMessage)
				assert.Contains(t, result, "Thread with")
			} else {
				// Only the single post — the sibling must NOT appear.
				assert.NotContains(t, result, siblingPostMessage)
			}
		})
	}
}

func TestToolCreatePostWithInlineFiles(t *testing.T) {
	tests := []struct {
		name        string
		files       []InlineFile
		failUploads bool
		wantErr     string // substring of the returned error; empty means success
	}{
		{
			name:  "creates files and attaches them to the post",
			files: []InlineFile{{Name: "report.md", Content: "# Report"}, {Name: "data.csv", Content: "a;b"}},
		},
		{
			name:        "failed file creation aborts the post",
			files:       []InlineFile{{Name: "broken.md", Content: "x"}},
			failUploads: true,
			wantErr:     `"broken.md"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channelID := model.NewId()
			teamID := model.NewId()

			var uploadedIDs []string
			postHit := false
			var postedPost model.Post

			mux := http.NewServeMux()
			mux.HandleFunc("/api/v4/channels/"+channelID, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&model.Channel{Id: channelID, TeamId: teamID, DisplayName: "Town Square"})
			})
			mux.HandleFunc("/api/v4/teams/"+teamID, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&model.Team{Id: teamID, DisplayName: "Core Team"})
			})
			mux.HandleFunc("/api/v4/files", func(w http.ResponseWriter, _ *http.Request) {
				if tt.failUploads {
					http.Error(w, "upload failed", http.StatusInternalServerError)
					return
				}
				id := model.NewId()
				uploadedIDs = append(uploadedIDs, id)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&model.FileUploadResponse{FileInfos: []*model.FileInfo{{Id: id}}})
			})
			mux.HandleFunc("/api/v4/posts", func(w http.ResponseWriter, r *http.Request) {
				postHit = true
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&postedPost))
				postedPost.Id = model.NewId()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&postedPost)
			})

			ts := httptest.NewServer(mux)
			defer ts.Close()

			provider := newTestProvider(t, ts.URL)
			mcpCtx := &MCPToolContext{Ctx: t.Context(), Client: newTestClient(ts.URL), AccessMode: AccessModeRemote}

			result, err := provider.toolCreatePost(mcpCtx, CreatePostArgs{
				ChannelID:          channelID,
				ChannelDisplayName: "Town Square",
				TeamDisplayName:    "Core Team",
				Message:            "hello",
				Files:              tt.files,
			})

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.False(t, postHit, "post endpoint must not be hit when inline file creation fails")
				return
			}
			require.NoError(t, err)
			assert.True(t, postHit, "post endpoint must be hit on success")
			assert.Equal(t, uploadedIDs, []string(postedPost.FileIds))
			assert.Contains(t, result, fmt.Sprintf("created and attached %d file(s)", len(tt.files)))
		})
	}
}

// TestPostToolsCombinedAttachmentCap pins the cap-before-upload ordering of the three
// posting resolvers: when resolved legacy attachment IDs plus requested inline files
// exceed the per-post cap, the resolver fails before any inline file is uploaded and
// before any post is created. It also pins that the cap counts RESOLVED attachment
// IDs: in remote mode attachments are skipped (zero IDs), so a full set of inline
// files must still be accepted.
func TestPostToolsCombinedAttachmentCap(t *testing.T) {
	channelID := model.NewId()
	teamID := model.NewId()
	meID := model.NewId()
	johnID := model.NewId()
	aliceID := model.NewId()
	bobID := model.NewId()

	// Legacy attachments are served from the local data directory (local mode only).
	legacyNames := []string{"legacy-0.txt", "legacy-1.txt", "legacy-2.txt"}
	dataDir := t.TempDir()
	for _, name := range legacyNames {
		require.NoError(t, os.WriteFile(filepath.Join(dataDir, name), []byte("legacy"), 0600))
	}
	originalGetDataDirectory := GetDataDirectoryInternal
	GetDataDirectoryInternal = func() (string, error) { return dataDir, nil }
	t.Cleanup(func() { GetDataDirectoryInternal = originalGetDataDirectory })

	// inlineNames mirrors the names produced by makeInlineFiles.
	inlineNames := func(n int) []string {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("file-%d.txt", i)
		}
		return names
	}

	resolvers := []struct {
		name string
		call func(p *MattermostToolProvider, mcpCtx *MCPToolContext, attachments []string, files []InlineFile) (string, error)
	}{
		{"create_post", func(p *MattermostToolProvider, mcpCtx *MCPToolContext, attachments []string, files []InlineFile) (string, error) {
			return p.toolCreatePost(mcpCtx, CreatePostArgs{
				ChannelID:          channelID,
				ChannelDisplayName: "Town Square",
				TeamDisplayName:    "Core Team",
				Message:            "hello",
				Attachments:        attachments,
				Files:              files,
			})
		}},
		{"dm", func(p *MattermostToolProvider, mcpCtx *MCPToolContext, attachments []string, files []InlineFile) (string, error) {
			return p.toolDM(mcpCtx, DMArgs{Username: "john", Message: "hello", Attachments: attachments, Files: files})
		}},
		{"group_message", func(p *MattermostToolProvider, mcpCtx *MCPToolContext, attachments []string, files []InlineFile) (string, error) {
			return p.toolGroupMessage(mcpCtx, GroupMessageArgs{Usernames: []string{"alice", "bob"}, Message: "hello", Attachments: attachments, Files: files})
		}},
	}

	tests := []struct {
		name        string
		accessMode  AccessMode
		attachments []string
		inlineCount int
		wantErr     string   // substring of the returned error; empty means success
		wantUploads []string // exact filenames the upload endpoint must see, in order
	}{
		{
			name:        "over the cap fails before any inline upload",
			accessMode:  AccessModeLocal,
			attachments: legacyNames,
			inlineCount: 8,
			wantErr:     "at most 10",
			wantUploads: legacyNames,
		},
		{
			name:        "remote-mode skipped attachments do not count against the cap",
			accessMode:  AccessModeRemote,
			attachments: legacyNames,
			inlineCount: maxFilesPerPost,
			wantUploads: inlineNames(maxFilesPerPost),
		},
	}

	for _, resolver := range resolvers {
		for _, tt := range tests {
			t.Run(resolver.name+" "+tt.name, func(t *testing.T) {
				var uploadedNames []string
				var uploadedIDs []string
				postHit := false
				var postedPost model.Post

				encode := func(w http.ResponseWriter, v any) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(v)
				}

				mux := http.NewServeMux()
				mux.HandleFunc("/api/v4/channels/"+channelID, func(w http.ResponseWriter, _ *http.Request) {
					encode(w, &model.Channel{Id: channelID, TeamId: teamID, DisplayName: "Town Square"})
				})
				mux.HandleFunc("/api/v4/teams/"+teamID, func(w http.ResponseWriter, _ *http.Request) {
					encode(w, &model.Team{Id: teamID, DisplayName: "Core Team"})
				})
				mux.HandleFunc("/api/v4/users/me", func(w http.ResponseWriter, _ *http.Request) {
					encode(w, &model.User{Id: meID, Username: "agent"})
				})
				mux.HandleFunc("/api/v4/users/username/john", func(w http.ResponseWriter, _ *http.Request) {
					encode(w, &model.User{Id: johnID, Username: "john"})
				})
				mux.HandleFunc("/api/v4/users/username/alice", func(w http.ResponseWriter, _ *http.Request) {
					encode(w, &model.User{Id: aliceID, Username: "alice"})
				})
				mux.HandleFunc("/api/v4/users/username/bob", func(w http.ResponseWriter, _ *http.Request) {
					encode(w, &model.User{Id: bobID, Username: "bob"})
				})
				mux.HandleFunc("/api/v4/channels/direct", func(w http.ResponseWriter, _ *http.Request) {
					encode(w, &model.Channel{Id: model.NewId(), Type: model.ChannelTypeDirect})
				})
				mux.HandleFunc("/api/v4/channels/group", func(w http.ResponseWriter, _ *http.Request) {
					encode(w, &model.Channel{Id: model.NewId(), Type: model.ChannelTypeGroup})
				})
				mux.HandleFunc("/api/v4/files", func(w http.ResponseWriter, r *http.Request) {
					id := model.NewId()
					uploadedNames = append(uploadedNames, r.URL.Query().Get("filename"))
					uploadedIDs = append(uploadedIDs, id)
					encode(w, &model.FileUploadResponse{FileInfos: []*model.FileInfo{{Id: id}}})
				})
				mux.HandleFunc("/api/v4/posts", func(w http.ResponseWriter, r *http.Request) {
					postHit = true
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&postedPost))
					postedPost.Id = model.NewId()
					encode(w, &postedPost)
				})

				ts := httptest.NewServer(mux)
				defer ts.Close()

				provider := newTestProvider(t, ts.URL)
				mcpCtx := &MCPToolContext{Ctx: t.Context(), Client: newTestClient(ts.URL), AccessMode: tt.accessMode}

				result, err := resolver.call(provider, mcpCtx, tt.attachments, makeInlineFiles(tt.inlineCount))

				if tt.wantErr != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.wantErr)
					assert.False(t, postHit, "no post may be created when the combined cap is exceeded")
				} else {
					require.NoError(t, err)
					assert.True(t, postHit, "post endpoint must be hit on success")
					assert.Equal(t, uploadedIDs, []string(postedPost.FileIds))
					assert.Contains(t, result, fmt.Sprintf("created and attached %d file(s)", tt.inlineCount))
				}
				assert.Equal(t, tt.wantUploads, uploadedNames, "upload endpoint must see exactly these filenames")
			})
		}
	}
}

func TestToolDMWithInlineFiles(t *testing.T) {
	meID := model.NewId()
	targetID := model.NewId()
	dmChannelID := model.NewId()

	var uploadChannelIDs []string
	var uploadedIDs []string
	var postedPost model.Post

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v4/users/me", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.User{Id: meID, Username: "agent"})
	})
	mux.HandleFunc("/api/v4/users/username/john", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.User{Id: targetID, Username: "john"})
	})
	mux.HandleFunc("/api/v4/channels/direct", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.Channel{Id: dmChannelID, Type: model.ChannelTypeDirect})
	})
	mux.HandleFunc("/api/v4/files", func(w http.ResponseWriter, r *http.Request) {
		uploadChannelIDs = append(uploadChannelIDs, r.URL.Query().Get("channel_id"))
		id := model.NewId()
		uploadedIDs = append(uploadedIDs, id)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.FileUploadResponse{FileInfos: []*model.FileInfo{{Id: id}}})
	})
	mux.HandleFunc("/api/v4/posts", func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&postedPost))
		postedPost.Id = model.NewId()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&postedPost)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Ctx: t.Context(), Client: newTestClient(ts.URL), AccessMode: AccessModeRemote}

	result, err := provider.toolDM(mcpCtx, DMArgs{
		Username: "john",
		Message:  "here is the report",
		Files:    []InlineFile{{Name: "report.md", Content: "# Report"}},
	})
	require.NoError(t, err)

	assert.Equal(t, []string{dmChannelID}, uploadChannelIDs, "inline files must be uploaded into the DM channel")
	assert.Equal(t, dmChannelID, postedPost.ChannelId)
	assert.Equal(t, uploadedIDs, []string(postedPost.FileIds))
	assert.Contains(t, result, "created and attached 1 file(s)")
}

func TestToolCreatePostDisplayNameValidation(t *testing.T) {
	teamID := model.NewId()

	tests := []struct {
		name            string
		channel         model.Channel
		channelName     string
		teamName        string
		wantErr         string // substring of the returned error; empty means success
		wantTeamFetched bool
	}{
		{
			name:            "team channel with matching names",
			channel:         model.Channel{TeamId: teamID, DisplayName: "Town Square", Type: model.ChannelTypeOpen},
			channelName:     "Town Square",
			teamName:        "Staff",
			wantTeamFetched: true,
		},
		{
			name:        "direct message channel without team_display_name",
			channel:     model.Channel{DisplayName: "alice, bob", Type: model.ChannelTypeDirect},
			channelName: "alice, bob",
		},
		{
			name:        "direct message channel with empty display name uses the get_channel_info placeholder",
			channel:     model.Channel{Type: model.ChannelTypeDirect},
			channelName: "Direct Message",
			teamName:    "Direct Message",
		},
		{
			name:        "direct message channel with empty display name rejects other names",
			channel:     model.Channel{Type: model.ChannelTypeDirect},
			channelName: "alice",
			wantErr:     "set to exactly 'Direct Message'",
		},
		{
			name:        "group message channel ignores team_display_name",
			channel:     model.Channel{DisplayName: "alice, bob, carol", Type: model.ChannelTypeGroup},
			channelName: "alice, bob, carol",
			teamName:    "Staff",
		},
		{
			name:            "channel name differing only by emoji",
			channel:         model.Channel{TeamId: teamID, DisplayName: "🚶‍♀️Company KPI Hallway", Type: model.ChannelTypeOpen},
			channelName:     "Company KPI Hallway",
			teamName:        "staff",
			wantTeamFetched: true,
		},
		{
			name:        "different channel name is rejected with the exact name to send",
			channel:     model.Channel{TeamId: teamID, DisplayName: "🚶‍♀️Company KPI Hallway", Type: model.ChannelTypeOpen},
			channelName: "Company KPI Lobby",
			teamName:    "Staff",
			wantErr:     "set to exactly '🚶‍♀️Company KPI Hallway'",
		},
		{
			name:            "different team name is rejected",
			channel:         model.Channel{TeamId: teamID, DisplayName: "Town Square", Type: model.ChannelTypeOpen},
			channelName:     "Town Square",
			teamName:        "Mattermost",
			wantErr:         "team_display_name mismatch: provided 'Mattermost'",
			wantTeamFetched: true,
		},
		{
			name:        "team channel requires team_display_name",
			channel:     model.Channel{TeamId: teamID, DisplayName: "Town Square", Type: model.ChannelTypeOpen},
			channelName: "Town Square",
			wantErr:     "team_display_name cannot be empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channelID := model.NewId()
			tt.channel.Id = channelID

			teamFetched := false
			postHit := false

			mux := http.NewServeMux()
			mux.HandleFunc("/api/v4/channels/"+channelID, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&tt.channel)
			})
			mux.HandleFunc("/api/v4/teams/"+teamID, func(w http.ResponseWriter, _ *http.Request) {
				teamFetched = true
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&model.Team{Id: teamID, DisplayName: "Staff"})
			})
			mux.HandleFunc("/api/v4/posts", func(w http.ResponseWriter, r *http.Request) {
				postHit = true
				var post model.Post
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&post))
				post.Id = model.NewId()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&post)
			})

			ts := httptest.NewServer(mux)
			defer ts.Close()

			provider := newTestProvider(t, ts.URL)
			mcpCtx := &MCPToolContext{Ctx: t.Context(), Client: newTestClient(ts.URL), AccessMode: AccessModeRemote}

			_, err := provider.toolCreatePost(mcpCtx, CreatePostArgs{
				ChannelID:          channelID,
				ChannelDisplayName: tt.channelName,
				TeamDisplayName:    tt.teamName,
				Message:            "hello",
			})

			assert.Equal(t, tt.wantTeamFetched, teamFetched)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.False(t, postHit, "post must not be created when validation fails")
				return
			}
			require.NoError(t, err)
			assert.True(t, postHit, "post endpoint must be hit on success")
		})
	}
}

func TestUserLookupAcceptsUserID(t *testing.T) {
	meID := model.NewId()
	john := &model.User{Id: model.NewId(), Username: "john"}
	unknownID := model.NewId()
	// squatter's username is victim's user ID.
	victim := &model.User{Id: model.NewId(), Username: "victim"}
	squatter := &model.User{Id: model.NewId(), Username: victim.Id}
	// longname is a real 26-character username that is no one's ID.
	longname := &model.User{Id: model.NewId(), Username: model.NewId()}
	// failingID is a user ID whose username lookup fails with a server error.
	failingID := model.NewId()

	tests := []struct {
		name      string
		value     string
		wantErr   string // substring of the returned error; empty means success
		wantMatch string // substring the successful result must contain
	}{
		{name: "username", value: "john", wantMatch: "john"},
		{name: "username with @", value: "@john", wantMatch: "john"},
		{name: "user ID falls back to ID lookup", value: john.Id, wantMatch: "john"},
		{name: "ID-shaped username that is no one's ID", value: longname.Username, wantMatch: longname.Username},
		{name: "username squatting on another user's ID is rejected", value: victim.Id, wantErr: "ambiguous"},
		{name: "server error on one lookup is not treated as not found", value: failingID, wantErr: "error getting user by username"},
		{name: "unknown username", value: "nobody", wantErr: `error getting user by username "nobody"`},
		{name: "unknown user ID", value: unknownID, wantErr: fmt.Sprintf("error getting user by username %q", unknownID)},
	}

	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(model.NewAppError("GetUser", "app.user.missing_account.const", nil, "", http.StatusNotFound))
	}
	mux.HandleFunc("/api/v4/users/me", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, &model.User{Id: meID, Username: "me"})
	})
	mux.HandleFunc("/api/v4/users/username/", func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, "/api/v4/users/username/") == failingID {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		for _, u := range []*model.User{john, squatter, longname} {
			if strings.TrimPrefix(r.URL.Path, "/api/v4/users/username/") == u.Username {
				writeJSON(w, u)
				return
			}
		}
		notFound(w)
	})
	mux.HandleFunc("/api/v4/users/", func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, "/api/v4/users/") == failingID {
			writeJSON(w, &model.User{Id: failingID, Username: "someone"})
			return
		}
		for _, u := range []*model.User{john, victim, squatter, longname} {
			if strings.TrimPrefix(r.URL.Path, "/api/v4/users/") == u.Id {
				writeJSON(w, u)
				return
			}
		}
		notFound(w)
	})
	mux.HandleFunc("/api/v4/channels/direct", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, &model.Channel{Id: model.NewId(), Type: model.ChannelTypeDirect})
	})
	mux.HandleFunc("/api/v4/posts", func(w http.ResponseWriter, r *http.Request) {
		var post model.Post
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&post))
		post.Id = model.NewId()
		writeJSON(w, &post)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Ctx: t.Context(), Client: newTestClient(ts.URL), AccessMode: AccessModeRemote}

	tools := []struct {
		name string
		call func(value string) (string, error)
	}{
		{"dm", func(value string) (string, error) {
			return provider.toolDM(mcpCtx, DMArgs{Username: value, Message: "hello"})
		}},
		{"get_user_by_username", func(value string) (string, error) {
			return provider.toolGetUserByUsername(mcpCtx, GetUserByUsernameArgs{Username: value})
		}},
	}

	for _, tool := range tools {
		for _, tt := range tests {
			t.Run(tool.name+"/"+tt.name, func(t *testing.T) {
				result, err := tool.call(tt.value)
				if tt.wantErr != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.wantErr)
					return
				}
				require.NoError(t, err)
				assert.Contains(t, result, tt.wantMatch)
			})
		}
	}
}

// TestCreatePostAcceptsGetChannelInfoNames pins that the display name
// get_channel_info reports is one create_post accepts on the first try,
// including for DMs and group messages whose stored display name is empty.
func TestCreatePostAcceptsGetChannelInfoNames(t *testing.T) {
	teamID := model.NewId()

	tests := []struct {
		name     string
		channel  model.Channel
		teamName string
		wantName string
	}{
		{name: "team channel", channel: model.Channel{Name: "town-square", DisplayName: "Town Square", Type: model.ChannelTypeOpen, TeamId: teamID}, teamName: "Staff", wantName: "Town Square"},
		{name: "direct message with empty display name", channel: model.Channel{Name: "a__b", Type: model.ChannelTypeDirect}, wantName: "Direct Message"},
		{name: "group message with empty display name", channel: model.Channel{Name: "abc", Type: model.ChannelTypeGroup}, wantName: "Group Message"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channelID := model.NewId()
			tt.channel.Id = channelID

			writeJSON := func(w http.ResponseWriter, v any) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
			}
			mux := http.NewServeMux()
			mux.HandleFunc("/api/v4/channels/"+channelID, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, &tt.channel) })
			mux.HandleFunc("/api/v4/channels/"+channelID+"/stats", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, &model.ChannelStats{ChannelId: channelID, MemberCount: 2})
			})
			mux.HandleFunc("/api/v4/teams/"+teamID, func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, &model.Team{Id: teamID, DisplayName: "Staff"})
			})
			mux.HandleFunc("/api/v4/posts", func(w http.ResponseWriter, r *http.Request) {
				var post model.Post
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&post))
				post.Id = model.NewId()
				writeJSON(w, &post)
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()

			provider := newTestProvider(t, ts.URL)
			mcpCtx := &MCPToolContext{Ctx: t.Context(), Client: newTestClient(ts.URL), AccessMode: AccessModeRemote}

			info, err := provider.toolGetChannelInfo(mcpCtx, GetChannelInfoArgs{ChannelID: channelID})
			require.NoError(t, err)

			var reported string
			for line := range strings.SplitSeq(info, "\n") {
				if name, ok := strings.CutPrefix(line, "Display Name: "); ok {
					reported = name
				}
			}
			require.Equal(t, tt.wantName, reported)

			_, err = provider.toolCreatePost(mcpCtx, CreatePostArgs{
				ChannelID:          channelID,
				ChannelDisplayName: reported,
				TeamDisplayName:    tt.teamName,
				Message:            "hello",
			})
			require.NoError(t, err)
		})
	}
}

func TestReadPostAttachmentOnlyAndReadFileRoundTrip(t *testing.T) {
	postID := model.NewId()
	channelID := model.NewId()
	teamID := model.NewId()
	userID := model.NewId()
	fileID := model.NewId()

	attachmentPost := &model.Post{
		Id:        postID,
		ChannelId: channelID,
		UserId:    userID,
		Message:   "",
		FileIds:   model.StringArray{fileID},
		Metadata: &model.PostMetadata{
			Files: []*model.FileInfo{{
				Id:       fileID,
				Name:     "release-notes.txt",
				MimeType: "text/plain",
				Size:     28,
			}},
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v4/posts/"+postID+"/thread", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.PostList{
			Order: []string{postID},
			Posts: map[string]*model.Post{postID: attachmentPost},
		})
	})
	mux.HandleFunc("/api/v4/posts/"+postID, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(attachmentPost)
	})
	mux.HandleFunc("/api/v4/channels/"+channelID, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.Channel{Id: channelID, TeamId: teamID, DisplayName: "Town Square"})
	})
	mux.HandleFunc("/api/v4/teams/"+teamID, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.Team{Id: teamID, DisplayName: "Core Team"})
	})
	mux.HandleFunc("/api/v4/users/"+userID, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.User{Id: userID, Username: "alice"})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	tests := []struct {
		name          string
		includeThread *bool
	}{
		{name: "include_thread default true", includeThread: nil},
		{name: "include_thread false", includeThread: new(false)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeFiles := &fakeFileContentService{content: files.Content{
				Name: "release-notes.txt", MimeType: "text/plain",
				TotalRunes: 28, Offset: 0, Returned: 28, HasText: true,
				Text: "Shipped attachment metadata.",
			}}
			provider := newTestProvider(t, ts.URL)
			provider.fileContentService = fakeFiles
			mcpCtx := &MCPToolContext{Ctx: t.Context(), Client: newTestClient(ts.URL), UserID: userID}

			out, err := provider.toolReadPost(mcpCtx, ReadPostArgs{PostID: postID, IncludeThread: tt.includeThread})
			require.NoError(t, err)
			assert.Contains(t, out, "Name: release-notes.txt")
			assert.Contains(t, out, "Type: text/plain")
			assert.Contains(t, out, "Size: 28 bytes")
			assert.Contains(t, out, "File ID: "+fileID)

			var surfacedFileID string
			for line := range strings.SplitSeq(out, "\n") {
				if id, ok := strings.CutPrefix(line, "File ID: "); ok {
					surfacedFileID = id
					break
				}
			}
			require.Equal(t, fileID, surfacedFileID)

			fileOut, err := provider.toolReadFile(mcpCtx, ReadFileArgs{FileID: surfacedFileID})
			require.NoError(t, err)
			assert.Equal(t, fileID, fakeFiles.gotFileID)
			assert.Contains(t, fileOut, "Shipped attachment metadata.")
		})
	}
}
