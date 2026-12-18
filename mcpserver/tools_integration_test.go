// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcpserver_test

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/testhelpers"
	"github.com/mattermost/mattermost/server/public/model"
)

// TestMCPToolsIntegration tests MCP tools against a real Mattermost instance
func TestMCPToolsIntegration(t *testing.T) {
	suite := SetupTestSuite(t)
	defer suite.TearDown()

	// Create MCP server with a file content service so read_file works end-to-end.
	suite.CreateMCPServerWithFileService(false, fileEvalService(suite))

	// Create Mattermost client for setup
	client := model.NewAPIv4Client(suite.serverURL)
	client.SetToken(suite.adminToken)

	// Setup test data
	testData := testhelpers.SetupBasicTestData(t, client, suite.adminToken)

	t.Run("CreatePostTool", func(t *testing.T) {
		t.Run("HappyPath", func(t *testing.T) {
			args := map[string]any{
				"channel_id":           testData.Channel.Id,
				"channel_display_name": testData.Channel.DisplayName,
				"team_display_name":    testData.Team.DisplayName,
				"message":              "Hello from MCP integration test!",
			}

			result, err := executeToolWithMCP(t, suite, "create_post", args)
			require.NoError(t, err, "create_post should succeed")
			assert.NotEmpty(t, result.Content, "create_post should return content")

			// Verify the post was actually created
			posts, _, err := client.GetPostsForChannel(context.Background(), testData.Channel.Id, 0, 10, "", false, false)
			require.NoError(t, err)
			found := false
			for _, post := range posts.Posts {
				if post.Message == "Hello from MCP integration test!" {
					found = true
					break
				}
			}
			assert.True(t, found, "Test post should be found in channel")
		})

		t.Run("InvalidChannelID", func(t *testing.T) {
			args := map[string]any{
				"channel_id": "invalid-channel-id",
				"message":    "This should fail",
			}

			_, err := executeToolWithMCP(t, suite, "create_post", args)
			require.Error(t, err, "create_post with invalid channel should fail")
		})

		t.Run("MissingParameters", func(t *testing.T) {
			args := map[string]any{
				"channel_id": testData.Channel.Id,
				// missing message
			}

			_, err := executeToolWithMCP(t, suite, "create_post", args)
			require.Error(t, err, "create_post without message should fail")
		})
	})

	t.Run("ReadChannelTool", func(t *testing.T) {
		t.Run("HappyPath", func(t *testing.T) {
			// Create a test post first
			testPost := testhelpers.CreateTestPost(t, client, testData.Channel.Id, "Test message for reading")

			args := map[string]any{
				"channel_id": testData.Channel.Id,
				"limit":      10,
			}

			result, err := executeToolWithMCP(t, suite, "read_channel", args)
			require.NoError(t, err, "read_channel should succeed")
			assert.NotEmpty(t, result.Content, "read_channel should return content")

			// Check that our test post appears in the results
			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, testPost.Id, "Response should contain the test post ID")
				}
			}
		})

		t.Run("InvalidChannelID", func(t *testing.T) {
			args := map[string]any{
				"channel_id": "invalid-channel-id",
				"limit":      10,
			}

			_, err := executeToolWithMCP(t, suite, "read_channel", args)
			require.Error(t, err, "read_channel with invalid channel should fail")
		})
	})

	t.Run("GetChannelInfoTool", func(t *testing.T) {
		t.Run("HappyPathWithChannelID", func(t *testing.T) {
			args := map[string]any{
				"channel_id": testData.Channel.Id,
			}

			result, err := executeToolWithMCP(t, suite, "get_channel_info", args)
			require.NoError(t, err, "get_channel_info should succeed")
			assert.NotEmpty(t, result.Content, "get_channel_info should return content")

			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, testData.Channel.Id, "Response should contain channel ID")
					assert.Contains(t, textContent.Text, testData.Channel.DisplayName, "Response should contain channel display name")
				}
			}
		})

		t.Run("LookupByDisplayName", func(t *testing.T) {
			args := map[string]any{
				"channel_name": testData.Channel.DisplayName,
				"team_id":      testData.Team.Id,
			}

			result, err := executeToolWithMCP(t, suite, "get_channel_info", args)
			require.NoError(t, err, "get_channel_info by display name should succeed")
			assert.NotEmpty(t, result.Content, "get_channel_info should return content")
		})

		t.Run("LookupByURLName", func(t *testing.T) {
			args := map[string]any{
				"channel_name": testData.Channel.Name,
				"team_id":      testData.Team.Id,
			}

			_, err := executeToolWithMCP(t, suite, "get_channel_info", args)
			require.NoError(t, err, "get_channel_info by URL name should succeed")
		})

		t.Run("InvalidChannelID", func(t *testing.T) {
			args := map[string]any{
				"channel_id": "invalid-channel-id",
			}

			_, err := executeToolWithMCP(t, suite, "get_channel_info", args)
			require.Error(t, err, "get_channel_info with invalid channel_id should fail")
		})

		t.Run("CrossTeamLookup", func(t *testing.T) {
			args := map[string]any{
				"channel_name": testData.Channel.Name,
				// missing team_id - should fall back to cross-team search
			}

			result, err := executeToolWithMCP(t, suite, "get_channel_info", args)
			require.NoError(t, err, "get_channel_info with channel name should succeed via cross-team search")
			assert.NotEmpty(t, result.Content, "get_channel_info should return content")
		})
	})

	t.Run("GetTeamInfoTool", func(t *testing.T) {
		t.Run("HappyPathWithTeamID", func(t *testing.T) {
			args := map[string]any{
				"team_id": testData.Team.Id,
			}

			result, err := executeToolWithMCP(t, suite, "get_team_info", args)
			require.NoError(t, err, "get_team_info should succeed")
			assert.NotEmpty(t, result.Content, "get_team_info should return content")

			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, testData.Team.Id, "Response should contain team ID")
					assert.Contains(t, textContent.Text, testData.Team.DisplayName, "Response should contain team display name")
				}
			}
		})

		t.Run("LookupByDisplayName", func(t *testing.T) {
			args := map[string]any{
				"team_name": testData.Team.DisplayName,
			}

			_, err := executeToolWithMCP(t, suite, "get_team_info", args)
			require.NoError(t, err, "get_team_info by display name should succeed")
		})

		t.Run("InvalidTeamID", func(t *testing.T) {
			args := map[string]any{
				"team_id": "invalid-team-id",
			}

			_, err := executeToolWithMCP(t, suite, "get_team_info", args)
			require.Error(t, err, "get_team_info with invalid team_id should fail")
		})
	})

	t.Run("SearchUsersTool", func(t *testing.T) {
		t.Run("HappyPath", func(t *testing.T) {
			args := map[string]any{
				"term":  testData.User.Username,
				"limit": 10,
			}

			result, err := executeToolWithMCP(t, suite, "search_users", args)
			require.NoError(t, err, "search_users should succeed")
			assert.NotEmpty(t, result.Content, "search_users should return content")

			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, testData.User.Username, "Response should contain the username")
				}
			}
		})

		t.Run("NoResultsFound", func(t *testing.T) {
			args := map[string]any{
				"term":  "nonexistent-user-xyz123",
				"limit": 10,
			}

			_, err := executeToolWithMCP(t, suite, "search_users", args)
			require.NoError(t, err, "search_users with no results should not error")
			// Should return empty results, not an error
		})

		t.Run("MissingSearchTerm", func(t *testing.T) {
			args := map[string]any{
				"limit": 10,
				// missing term
			}

			_, err := executeToolWithMCP(t, suite, "search_users", args)
			require.Error(t, err, "search_users without term should fail")
		})
	})

	t.Run("ReadPostTool", func(t *testing.T) {
		// Create a test post for reading
		testPost := testhelpers.CreateTestPost(t, client, testData.Channel.Id, "Test post for reading")

		t.Run("HappyPath", func(t *testing.T) {
			args := map[string]any{
				"post_id":        testPost.Id,
				"include_thread": true,
			}

			result, err := executeToolWithMCP(t, suite, "read_post", args)
			require.NoError(t, err, "read_post should succeed")
			assert.NotEmpty(t, result.Content, "read_post should return content")

			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, testPost.Id, "Response should contain post ID")
					assert.Contains(t, textContent.Text, "Test post for reading", "Response should contain post message")
				}
			}
		})

		t.Run("AttachmentOnlyPost", func(t *testing.T) {
			ctx := context.Background()
			body := []byte("Hello from attachment-only post!")
			upload, _, err := client.UploadFile(ctx, body, testData.Channel.Id, "attachment-only.txt")
			require.NoError(t, err, "UploadFile should succeed")
			require.NotEmpty(t, upload.FileInfos, "UploadFile should return file info")
			fileInfo := upload.FileInfos[0]

			attachmentPost, _, err := client.CreatePost(ctx, &model.Post{
				ChannelId: testData.Channel.Id,
				Message:   "",
				FileIds:   []string{fileInfo.Id},
			})
			require.NoError(t, err, "CreatePost for attachment-only post should succeed")

			for _, includeThread := range []bool{true, false} {
				result, readPostErr := executeToolWithMCP(t, suite, "read_post", map[string]any{
					"post_id":        attachmentPost.Id,
					"include_thread": includeThread,
				})
				require.NoError(t, readPostErr, "read_post should succeed")
				require.NotEmpty(t, result.Content)

				textContent, ok := result.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				assert.Contains(t, textContent.Text, "Name: attachment-only.txt")
				assert.Contains(t, textContent.Text, "File ID: "+fileInfo.Id)
				assert.Contains(t, textContent.Text, "Type: text/plain")
				assert.Contains(t, textContent.Text, "Size: 32 bytes")

				var surfacedFileID string
				for line := range strings.SplitSeq(textContent.Text, "\n") {
					if id, found := strings.CutPrefix(line, "File ID: "); found {
						surfacedFileID = id
						break
					}
				}
				require.Equal(t, fileInfo.Id, surfacedFileID)

				readResult, readFileErr := executeToolWithMCP(t, suite, "read_file", map[string]any{
					"file_id": surfacedFileID,
				})
				require.NoError(t, readFileErr, "read_file with File ID from read_post should succeed")
				require.NotEmpty(t, readResult.Content)
				readText, ok := readResult.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				assert.Contains(t, readText.Text, string(body))
			}

			channelResult, err := executeToolWithMCP(t, suite, "read_channel", map[string]any{
				"channel_id": testData.Channel.Id,
				"limit":      10,
			})
			require.NoError(t, err, "read_channel should succeed")
			require.NotEmpty(t, channelResult.Content)
			channelText, ok := channelResult.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			assert.Contains(t, channelText.Text, "File ID: "+fileInfo.Id)
			assert.Contains(t, channelText.Text, "Name: attachment-only.txt")
		})

		t.Run("InvalidPostID", func(t *testing.T) {
			args := map[string]any{
				"post_id": "invalid-post-id",
			}

			_, err := executeToolWithMCP(t, suite, "read_post", args)
			require.Error(t, err, "read_post with invalid ID should fail")
		})
	})

	t.Run("CreateChannelTool", func(t *testing.T) {
		t.Run("HappyPath", func(t *testing.T) {
			args := map[string]any{
				"name":         "test-created-channel",
				"display_name": "Test Created Channel",
				"type":         "O",
				"team_id":      testData.Team.Id,
			}

			result, err := executeToolWithMCP(t, suite, "create_channel", args)
			require.NoError(t, err, "create_channel should succeed")
			assert.NotEmpty(t, result.Content, "create_channel should return content")
		})

		t.Run("InvalidTeamID", func(t *testing.T) {
			args := map[string]any{
				"name":         "test-channel-fail",
				"display_name": "Test Channel Fail",
				"type":         "O",
				"team_id":      "invalid-team-id",
			}

			_, err := executeToolWithMCP(t, suite, "create_channel", args)
			require.Error(t, err, "create_channel with invalid team_id should fail")
		})
	})

	t.Run("SearchPostsTool", func(t *testing.T) {
		t.Run("HappyPath", func(t *testing.T) {
			// Create a test post with unique content for searching
			testMessage := "unique-search-test-message-12345"
			createdPost := testhelpers.CreateTestPost(t, client, testData.Channel.Id, testMessage)

			// Simple search test - just verify the API call works
			args := map[string]any{
				"query":         testMessage,
				"team_id":       testData.Team.Id,
				"keyword_limit": 10,
			}

			result, err := executeToolWithMCP(t, suite, "search_posts", args)
			require.NoError(t, err, "search_posts should not error")
			assert.NotEmpty(t, result.Content, "search_posts should return content")

			// Check that we get a valid response (either posts found or none found message)
			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.NotEmpty(t, textContent.Text, "Response should have content")
				}
			}

			// Clean up
			_, err = client.DeletePost(context.Background(), createdPost.Id)
			require.NoError(t, err, "Should be able to clean up test post")
		})

		t.Run("NoResultsFound", func(t *testing.T) {
			args := map[string]any{
				"query":         "nonexistent-search-term-xyz123",
				"keyword_limit": 10,
			}

			_, err := executeToolWithMCP(t, suite, "search_posts", args)
			require.NoError(t, err, "search_posts with no results should not error")
		})

		t.Run("ModifiersWithAndWithoutTeam", func(t *testing.T) {
			ctx := context.Background()
			data := seedChannelConversation(t, suite.serverURL, suite.adminToken)

			// A second team, also with the requesting admin as a member, holding a
			// same-named channel and a matching post from Alice.
			otherTeam := testhelpers.CreateTestTeam(t, client, "other-eval-team", "Other Eval Team")
			otherChannel := testhelpers.CreateTestChannel(t, client, otherTeam.Id, data.channel.Name, "Other Migration Planning")
			testhelpers.AddUserToTeam(t, client, otherTeam.Id, data.alice.Id)
			testhelpers.AddUserToChannel(t, client, otherChannel.Id, data.alice.Id)

			aliceClient := model.NewAPIv4Client(suite.serverURL)
			_, _, err := aliceClient.Login(ctx, data.alice.Username, "EvalTest123!")
			require.NoError(t, err)
			otherTeamPost, _, err := aliceClient.CreatePost(ctx, &model.Post{
				ChannelId: otherChannel.Id,
				Message:   "The MySQL replica for the other team is already provisioned.",
			})
			require.NoError(t, err)

			uniqueChannel := testhelpers.CreateTestChannel(t, client, otherTeam.Id, "mysql-ops", "MySQL Ops")
			testhelpers.AddUserToChannel(t, client, uniqueChannel.Id, data.alice.Id)
			uniquePost, _, err := aliceClient.CreatePost(ctx, &model.Post{
				ChannelId: uniqueChannel.Id,
				Message:   "MySQL backups now run hourly.",
			})
			require.NoError(t, err)

			admin, _, err := client.GetMe(ctx, "")
			require.NoError(t, err)
			dm, _, err := client.CreateDirectChannel(ctx, admin.Id, data.alice.Id)
			require.NoError(t, err)
			dmPost, _, err := aliceClient.CreatePost(ctx, &model.Post{
				ChannelId: dm.Id,
				Message:   "Quick heads-up: the MySQL credentials rotate tonight.",
			})
			require.NoError(t, err)

			// Charlie's post in the eval channel also mentions MySQL.
			charlieMarker := "500GB of data"

			tests := []struct {
				name    string
				args    map[string]any
				want    []string
				notWant []string
				wantErr string
			}{
				{
					name:    "from without team_id covers every team",
					args:    map[string]any{"query": "MySQL", "from": data.alice.Username},
					want:    []string{"Post ID: " + data.aliceRollbackPost.Id, "Post ID: " + otherTeamPost.Id, "Post ID: " + dmPost.Id},
					notWant: []string{charlieMarker},
				},
				{
					name:    "from with team_id stays in that team",
					args:    map[string]any{"query": "MySQL", "from": data.alice.Username, "team_id": data.team.Id},
					want:    []string{"Post ID: " + data.aliceRollbackPost.Id, "Post ID: " + dmPost.Id},
					notWant: []string{otherTeamPost.Id, charlieMarker},
				},
				{
					name:    "from with channel_id stays in that channel",
					args:    map[string]any{"query": "MySQL", "from": data.alice.Username, "channel_id": data.channel.Id},
					want:    []string{"Post ID: " + data.aliceRollbackPost.Id},
					notWant: []string{otherTeamPost.Id, dmPost.Id, charlieMarker},
				},
				{
					name:    "in by unique channel name without team_id searches that channel",
					args:    map[string]any{"query": "MySQL", "in": uniqueChannel.Name},
					want:    []string{"Post ID: " + uniquePost.Id},
					notWant: []string{data.aliceRollbackPost.Id, otherTeamPost.Id, dmPost.Id},
				},
				{
					name:    "in by channel name shared across teams lists the candidates",
					args:    map[string]any{"query": "MySQL", "in": data.channel.Name},
					want:    []string{"ID: " + data.channel.Id, "ID: " + otherChannel.Id},
					notWant: []string{data.aliceRollbackPost.Id, otherTeamPost.Id},
				},
				{
					name:    "in by shared channel name with team_id searches that team",
					args:    map[string]any{"query": "MySQL", "in": data.channel.Name, "team_id": otherTeam.Id},
					want:    []string{"Post ID: " + otherTeamPost.Id},
					notWant: []string{data.aliceRollbackPost.Id, dmPost.Id},
				},
				{
					name:    "in by channel ID without team_id matches only that channel",
					args:    map[string]any{"query": "MySQL", "in": data.channel.Id},
					want:    []string{"Post ID: " + data.aliceRollbackPost.Id},
					notWant: []string{otherTeamPost.Id, dmPost.Id},
				},
				{
					name:    "in by DM channel ID",
					args:    map[string]any{"query": "MySQL", "in": dm.Id},
					want:    []string{"Post ID: " + dmPost.Id},
					notWant: []string{data.aliceRollbackPost.Id, otherTeamPost.Id},
				},
				{
					name:    "in by unknown channel name",
					args:    map[string]any{"query": "MySQL", "in": "no-such-channel"},
					wantErr: "no channel named",
				},
			}

			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					result, err := executeToolWithMCP(t, suite, "search_posts", tt.args)
					if tt.wantErr != "" {
						require.Error(t, err)
						assert.Contains(t, err.Error(), tt.wantErr)
						return
					}
					require.NoError(t, err)
					var text string
					for _, c := range result.Content {
						if tc, ok := c.(*mcp.TextContent); ok {
							text += tc.Text
						}
					}

					for _, want := range tt.want {
						assert.Equal(t, 1, strings.Count(text, want), "%q should appear exactly once in:\n%s", want, text)
					}
					for _, notWant := range tt.notWant {
						assert.NotContains(t, text, notWant)
					}
				})
			}
		})
	})

	t.Run("AddChannelMemberTool", func(t *testing.T) {
		// Create a new user to add to channel
		newUser := testhelpers.CreateTestUser(t, client, "channelmember", "channelmember@example.com", "testpassword")
		testhelpers.AddUserToTeam(t, client, testData.Team.Id, newUser.Id)

		t.Run("HappyPath", func(t *testing.T) {
			args := map[string]any{
				"user_id":    newUser.Id,
				"channel_id": testData.Channel.Id,
			}

			result, err := executeToolWithMCP(t, suite, "add_channel_member", args)
			require.NoError(t, err, "add_channel_member should succeed")
			assert.NotEmpty(t, result.Content, "add_channel_member should return content")

			// Verify the response mentions success
			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, "Successfully added user", "Response should indicate success")
				}
			}

			// Verify user was actually added to channel
			members, _, err := client.GetChannelMembers(context.Background(), testData.Channel.Id, 0, 100, "")
			require.NoError(t, err)
			found := false
			for _, member := range members {
				if member.UserId == newUser.Id {
					found = true
					break
				}
			}
			assert.True(t, found, "User should be found in channel members")
		})

		t.Run("InvalidChannelID", func(t *testing.T) {
			args := map[string]any{
				"user_id":    newUser.Id,
				"channel_id": "invalid-channel-id",
			}

			_, err := executeToolWithMCP(t, suite, "add_channel_member", args)
			require.Error(t, err, "add_channel_member with invalid channel ID should fail")
		})

		t.Run("InvalidUserID", func(t *testing.T) {
			args := map[string]any{
				"user_id":    "invalid-user-id",
				"channel_id": testData.Channel.Id,
			}

			_, err := executeToolWithMCP(t, suite, "add_channel_member", args)
			require.Error(t, err, "add_channel_member with invalid user ID should fail")
		})
	})

	t.Run("AddTeamMemberTool", func(t *testing.T) {
		// add_team_member is a production tool (promoted from dev mode).
		newUser := testhelpers.CreateTestUser(t, client, "teammember", "teammember@example.com", "testpassword")

		t.Run("HappyPath", func(t *testing.T) {
			args := map[string]any{
				"user_id": newUser.Id,
				"team_id": testData.Team.Id,
			}

			result, err := executeToolWithMCP(t, suite, "add_team_member", args)
			require.NoError(t, err, "add_team_member should succeed")
			assert.NotEmpty(t, result.Content, "add_team_member should return content")

			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, "Successfully added user", "Response should indicate success")
				}
			}
		})

		t.Run("InvalidUserID", func(t *testing.T) {
			args := map[string]any{
				"user_id": "invalid-user-id",
				"team_id": testData.Team.Id,
			}

			_, err := executeToolWithMCP(t, suite, "add_team_member", args)
			require.Error(t, err, "add_team_member with invalid user ID should fail")
		})
	})

	t.Run("DMTool", func(t *testing.T) {
		t.Run("DMToSelf", func(t *testing.T) {
			args := map[string]any{
				"message": "Test DM to myself from integration test!",
			}

			result, err := executeToolWithMCP(t, suite, "dm", args)
			require.NoError(t, err, "dm should succeed")
			assert.NotEmpty(t, result.Content, "dm should return content")

			// Verify the response mentions success
			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, "Successfully sent DM to yourself", "Response should indicate success")
					assert.Contains(t, textContent.Text, "with ID:", "Response should include post ID")
				}
			}

			// Get user to find DM channel
			user, _, err := client.GetMe(context.Background(), "")
			require.NoError(t, err)

			// Get DM channel with self (userID__userID format)
			dmChannel, _, err := client.CreateDirectChannel(context.Background(), user.Id, user.Id)
			require.NoError(t, err)

			// Verify the post was actually created in the DM channel
			posts, _, err := client.GetPostsForChannel(context.Background(), dmChannel.Id, 0, 10, "", false, false)
			require.NoError(t, err)
			found := false
			for _, post := range posts.Posts {
				if post.Message == "Test DM to myself from integration test!" {
					found = true
					break
				}
			}
			assert.True(t, found, "Test DM post should be found in self DM channel")
		})

		t.Run("DMToUserByUsername", func(t *testing.T) {
			// Create a target user to DM
			targetUser := testhelpers.CreateTestUser(t, client, "dmtarget", "dmtarget@example.com", "testpassword")

			args := map[string]any{
				"username": targetUser.Username,
				"message":  "Hello from DM integration test!",
			}

			result, err := executeToolWithMCP(t, suite, "dm", args)
			require.NoError(t, err, "dm to user by username should succeed")
			assert.NotEmpty(t, result.Content, "dm should return content")

			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, "Successfully sent DM to @"+targetUser.Username, "Response should indicate DM to target user")
				}
			}

			// Get current user to find DM channel
			currentUser, _, err := client.GetMe(context.Background(), "")
			require.NoError(t, err)

			// Verify post was created in the DM channel
			dmChannel, _, err := client.CreateDirectChannel(context.Background(), currentUser.Id, targetUser.Id)
			require.NoError(t, err)

			posts, _, err := client.GetPostsForChannel(context.Background(), dmChannel.Id, 0, 10, "", false, false)
			require.NoError(t, err)
			found := false
			for _, post := range posts.Posts {
				if post.Message == "Hello from DM integration test!" {
					found = true
					break
				}
			}
			assert.True(t, found, "Test DM post should be found in DM channel with target user")
		})

		t.Run("DMToSelfByOwnUsername", func(t *testing.T) {
			// Get current user's username
			currentUser, _, err := client.GetMe(context.Background(), "")
			require.NoError(t, err)

			args := map[string]any{
				"username": currentUser.Username,
				"message":  "DM to myself by username!",
			}

			result, err := executeToolWithMCP(t, suite, "dm", args)
			require.NoError(t, err, "dm to self by own username should succeed")
			assert.NotEmpty(t, result.Content, "dm should return content")

			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, "Successfully sent DM to yourself", "Response should indicate self DM")
				}
			}
		})

		t.Run("InvalidUsername", func(t *testing.T) {
			args := map[string]any{
				"username": "nonexistent-user-xyz999",
				"message":  "This should fail",
			}

			_, err := executeToolWithMCP(t, suite, "dm", args)
			require.Error(t, err, "dm with nonexistent username should fail")
		})

		t.Run("EmptyMessage", func(t *testing.T) {
			args := map[string]any{
				"message": "",
			}

			_, err := executeToolWithMCP(t, suite, "dm", args)
			require.Error(t, err, "dm with empty message should fail")
		})

		t.Run("MissingMessage", func(t *testing.T) {
			args := map[string]any{
				// missing message field
			}

			_, err := executeToolWithMCP(t, suite, "dm", args)
			require.Error(t, err, "dm without message should fail")
		})
	})

	t.Run("GroupMessageTool", func(t *testing.T) {
		t.Run("HappyPath", func(t *testing.T) {
			// Create two target users for the group message
			gmUser1 := testhelpers.CreateTestUser(t, client, "gmuser1", "gmuser1@example.com", "testpassword")
			gmUser2 := testhelpers.CreateTestUser(t, client, "gmuser2", "gmuser2@example.com", "testpassword")

			args := map[string]any{
				"usernames": []string{gmUser1.Username, gmUser2.Username},
				"message":   "Hello group from integration test!",
			}

			result, err := executeToolWithMCP(t, suite, "group_message", args)
			require.NoError(t, err, "group_message should succeed")
			assert.NotEmpty(t, result.Content, "group_message should return content")

			if len(result.Content) > 0 {
				if textContent, ok := result.Content[0].(*mcp.TextContent); ok {
					assert.Contains(t, textContent.Text, "Successfully sent group message to", "Response should indicate success")
					assert.Contains(t, textContent.Text, "with ID:", "Response should include post ID")
				}
			}

			// Verify the GM channel was created with the right members
			currentUser, _, err := client.GetMe(context.Background(), "")
			require.NoError(t, err)

			gmChannel, _, err := client.CreateGroupChannel(context.Background(), []string{currentUser.Id, gmUser1.Id, gmUser2.Id})
			require.NoError(t, err)

			posts, _, err := client.GetPostsForChannel(context.Background(), gmChannel.Id, 0, 10, "", false, false)
			require.NoError(t, err)
			found := false
			for _, post := range posts.Posts {
				if post.Message == "Hello group from integration test!" {
					found = true
					break
				}
			}
			assert.True(t, found, "Group message post should be found in GM channel")
		})

		t.Run("TooFewTargets", func(t *testing.T) {
			gmUser := testhelpers.CreateTestUser(t, client, "gmuser-solo", "gmuser-solo@example.com", "testpassword")

			args := map[string]any{
				"usernames": []string{gmUser.Username},
				"message":   "This should fail — only one target",
			}

			_, err := executeToolWithMCP(t, suite, "group_message", args)
			require.Error(t, err, "group_message with only 1 target should fail")
		})
	})
}

// executeToolWithMCP creates a test MCP client session connected to the server and calls the tool
func executeToolWithMCP(t *testing.T, suite *TestSuite, toolName string, args map[string]any) (*mcp.CallToolResult, error) {
	require.NotNil(t, suite.mcpServer, "MCP server must be created before creating client sessions")
	return testhelpers.ExecuteMCPTool(t, suite.mcpServer.GetMCPServer(), toolName, args)
}
