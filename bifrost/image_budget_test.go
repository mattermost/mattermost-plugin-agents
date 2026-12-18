// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	mmapimocks "github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost/server/public/model"
)

// paddedTestPNG builds a valid PNG header of size width x height padded to
// rawLen bytes so http.DetectContentType and image.DecodeConfig see the real
// type and dimensions while base64.StdEncoding.EncodedLen reflects rawLen.
func paddedTestPNG(t *testing.T, width, height, rawLen int) []byte {
	t.Helper()
	base := encodeTestImage(t, "image/png", width, height)
	require.LessOrEqual(t, len(base), rawLen)
	buf := make([]byte, rawLen)
	copy(buf, base)
	return buf
}

func TestPerImageBase64ByteLimit(t *testing.T) {
	const limit = 1000 // base64 bytes; 750 raw bytes encodes to exactly 1000 base64 bytes
	atLimit := paddedTestPNG(t, 4, 4, 750)
	overLimit := paddedTestPNG(t, 12, 8, 751)
	require.Equal(t, limit, base64.StdEncoding.EncodedLen(len(atLimit)))
	require.Greater(t, base64.StdEncoding.EncodedLen(len(overLimit)), limit)

	tests := []struct {
		name        string
		file        llm.File
		limits      imageLimits
		wantOmitted bool
		wantParts   []string
	}{
		{
			name: "image at exact base64 byte limit is sent inline",
			file: llm.File{
				FileID:   "f-exact",
				Name:     "exact.png",
				MimeType: "image/png",
				Data:     atLimit,
			},
			limits:      imageLimits{maxImageBase64Bytes: limit},
			wantOmitted: false,
		},
		{
			name: "image one byte over base64 byte limit is replaced with placeholder",
			file: llm.File{
				FileID:   "f-big",
				Name:     "huge.png",
				MimeType: "image/png",
				Data:     overLimit,
			},
			limits:      imageLimits{maxImageBase64Bytes: limit},
			wantOmitted: true,
			wantParts: []string{
				"Image omitted because its encoded size",
				fmt.Sprintf("%d bytes", base64.StdEncoding.EncodedLen(len(overLimit))),
				fmt.Sprintf("%d bytes", limit),
				"huge.png",
				"12x8",
				"File ID: f-big",
			},
		},
		{
			name: "zero per-image byte limit disables byte omission",
			file: llm.File{
				FileID:   "f-nolimit",
				Name:     "huge.png",
				MimeType: "image/png",
				Data:     overLimit,
			},
			limits:      imageLimits{},
			wantOmitted: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			posts := []llm.Post{{
				Role:    llm.PostRoleUser,
				Message: "check this",
				Files:   []llm.File{tt.file},
			}}
			rules := messageRules{imageLimits: tt.limits}

			chatMsgs := convertMessages(posts, rules)
			require.Len(t, chatMsgs, 1)
			require.Len(t, chatMsgs[0].Content.ContentBlocks, 2)
			chatBlock := chatMsgs[0].Content.ContentBlocks[1]

			respMsgs := convertToResponsesMessages(posts, rules)
			require.Len(t, respMsgs, 1)
			require.Len(t, respMsgs[0].Content.ContentBlocks, 2)
			respBlock := respMsgs[0].Content.ContentBlocks[1]

			if tt.wantOmitted {
				assert.Equal(t, schemas.ChatContentBlockTypeText, chatBlock.Type)
				require.NotNil(t, chatBlock.Text)
				assert.Equal(t, schemas.ResponsesInputMessageContentBlockTypeText, respBlock.Type)
				require.NotNil(t, respBlock.Text)
				assert.Equal(t, *chatBlock.Text, *respBlock.Text)
				for _, want := range tt.wantParts {
					assert.Contains(t, *chatBlock.Text, want)
				}
				return
			}

			assert.Equal(t, schemas.ChatContentBlockType("image_url"), chatBlock.Type)
			require.NotNil(t, chatBlock.ImageURLStruct)
			assert.Equal(t, schemas.ResponsesInputMessageContentBlockTypeImage, respBlock.Type)
			require.NotNil(t, respBlock.ImageURL)
			assert.Equal(t, chatBlock.ImageURLStruct.URL, *respBlock.ImageURL)
		})
	}
}

func TestRequestImageBudget(t *testing.T) {
	imgBytes := func(rawLen int) []byte {
		return paddedTestPNG(t, 10, 20, rawLen)
	}
	makeImageFile := func(id, name string, w, h, rawLen int) llm.File {
		return llm.File{
			FileID:   id,
			Name:     name,
			MimeType: "image/png",
			Width:    w,
			Height:   h,
			Data:     imgBytes(rawLen),
		}
	}

	// 300 raw bytes == 400 base64 bytes.
	const unitRaw = 300
	const unitB64 = 400
	require.Equal(t, unitB64, base64.StdEncoding.EncodedLen(unitRaw))

	tests := []struct {
		name               string
		posts              []llm.Post
		limits             imageLimits
		wantInlineFileIDs  []string
		wantOmittedFileIDs []string
	}{
		{
			name: "under budget leaves all images inline unchanged",
			posts: []llm.Post{
				{Role: llm.PostRoleUser, Message: "m1", Files: []llm.File{makeImageFile("f1", "a.png", 100, 50, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "ok"},
				{Role: llm.PostRoleUser, Message: "m2", Files: []llm.File{makeImageFile("f2", "b.png", 200, 100, unitRaw)}},
			},
			limits:             imageLimits{maxRequestImages: 2, maxRequestBytes: 2 * unitB64},
			wantInlineFileIDs:  []string{"f1", "f2"},
			wantOmittedFileIDs: nil,
		},
		{
			name: "over count budget keeps current turn first then newest history",
			posts: []llm.Post{
				{Role: llm.PostRoleUser, Message: "m1", Files: []llm.File{makeImageFile("f1", "old1.png", 100, 50, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "r1"},
				{Role: llm.PostRoleUser, Message: "m2", Files: []llm.File{makeImageFile("f2", "old2.png", 200, 100, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "r2"},
				{Role: llm.PostRoleUser, Message: "m3", Files: []llm.File{makeImageFile("f3", "mid.png", 300, 150, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "r3"},
				{Role: llm.PostRoleUser, Message: "m4", Files: []llm.File{makeImageFile("f4", "now.png", 400, 200, unitRaw)}},
			},
			// maxRequestImages=3 -> countStep=1, minDrop=1 -> drops oldest (f1), keeps f2, f3, f4.
			limits:             imageLimits{maxRequestImages: 3},
			wantInlineFileIDs:  []string{"f2", "f3", "f4"},
			wantOmittedFileIDs: []string{"f1"},
		},
		{
			name: "current turn priority preserved even when tool round follows last user post",
			posts: []llm.Post{
				{Role: llm.PostRoleUser, Message: "m1", Files: []llm.File{makeImageFile("f1", "old.png", 100, 50, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "r1"},
				{Role: llm.PostRoleUser, Message: "m2", Files: []llm.File{
					makeImageFile("f2", "cur1.png", 200, 100, unitRaw),
					makeImageFile("f3", "cur2.png", 300, 150, unitRaw),
				}},
				{Role: llm.PostRoleBot, ToolUse: []llm.ToolCall{{ID: "tc1", Name: "lookup", Arguments: json.RawMessage(`{}`), Result: "done"}}},
			},
			limits:             imageLimits{maxRequestImages: 2},
			wantInlineFileIDs:  []string{"f2", "f3"},
			wantOmittedFileIDs: []string{"f1"},
		},
		{
			name: "over total byte budget keeps current turn first and replaces older with descriptors",
			posts: []llm.Post{
				{Role: llm.PostRoleUser, Message: "m1", Files: []llm.File{makeImageFile("f1", "first.png", 1920, 1080, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "r1"},
				{Role: llm.PostRoleUser, Message: "m2", Files: []llm.File{makeImageFile("f2", "second.png", 1280, 720, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "r2"},
				{Role: llm.PostRoleUser, Message: "m3", Files: []llm.File{makeImageFile("f3", "current.png", 800, 600, 2*unitRaw)}},
			},
			// Total = 4*unitB64, max = 3*unitB64 -> byteStep = 300, minDrop = 400 -> targetDrop = 600 -> drops f1+f2 (800), keeps f3 (800).
			limits:             imageLimits{maxRequestBytes: 3 * unitB64},
			wantInlineFileIDs:  []string{"f3"},
			wantOmittedFileIDs: []string{"f1", "f2"},
		},
		{
			name: "current turn alone over budget drops all history and caps current turn safely",
			posts: []llm.Post{
				{Role: llm.PostRoleUser, Message: "m1", Files: []llm.File{makeImageFile("f1", "hist.png", 100, 50, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "r1"},
				{Role: llm.PostRoleUser, Message: "m2", Files: []llm.File{
					makeImageFile("f2", "cur1.png", 200, 100, unitRaw),
					makeImageFile("f3", "cur2.png", 300, 150, unitRaw),
					makeImageFile("f4", "cur3.png", 400, 200, unitRaw),
				}},
			},
			limits:             imageLimits{maxRequestImages: 2},
			wantInlineFileIDs:  []string{"f2", "f3"},
			wantOmittedFileIDs: []string{"f1", "f4"},
		},
		{
			name: "single image exceeding total byte budget is omitted per-image without evicting valid history",
			posts: []llm.Post{
				{Role: llm.PostRoleUser, Message: "m1", Files: []llm.File{makeImageFile("f1", "ok1.png", 100, 50, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "r1"},
				{Role: llm.PostRoleUser, Message: "m2", Files: []llm.File{makeImageFile("f2", "ok2.png", 100, 50, unitRaw)}},
				{Role: llm.PostRoleBot, Message: "r2"},
				{Role: llm.PostRoleUser, Message: "m3", Files: []llm.File{makeImageFile("f3", "impossible.png", 100, 50, 4*unitRaw)}},
			},
			// maxRequestBytes = 3*unitB64; f3 alone is 4*unitB64 so Pass 1 omits f3 and f1+f2 (2*unitB64) stay inline.
			limits:             imageLimits{maxRequestBytes: 3 * unitB64},
			wantInlineFileIDs:  []string{"f1", "f2"},
			wantOmittedFileIDs: []string{"f3"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prepared := prepareRequestImages(tt.posts, tt.limits)

			var gotInline, gotOmitted []string
			for postIdx, post := range tt.posts {
				for fileIdx, file := range post.Files {
					item := prepared[postIdx][fileIdx]
					if item.placeholder == "" {
						gotInline = append(gotInline, file.FileID)
					} else {
						gotOmitted = append(gotOmitted, file.FileID)
						// Every descriptor/placeholder carries file name, dimensions, and File ID.
						assert.Contains(t, item.placeholder, file.Name)
						assert.Contains(t, item.placeholder, fmt.Sprintf("%dx%d", file.Width, file.Height))
						assert.Contains(t, item.placeholder, "File ID: "+file.FileID)
					}
				}
			}

			assert.Equal(t, tt.wantInlineFileIDs, gotInline)
			assert.Equal(t, tt.wantOmittedFileIDs, gotOmitted)
		})
	}
}

// TestRequestImageBudgetChunkedPrefixStability verifies that once a thread
// crosses the image count or byte budget, the eviction cutoff advances in
// quantized 25% chunks rather than shifting by one image every turn, keeping
// earlier messages identical across intermediate turns for prompt caching.
func TestRequestImageBudgetChunkedPrefixStability(t *testing.T) {
	imgData := paddedTestPNG(t, 16, 16, 300) // 400 base64 bytes
	buildThread := func(n int) []llm.Post {
		posts := make([]llm.Post, 0, n*2)
		for i := range n {
			posts = append(posts, llm.Post{
				Role:    llm.PostRoleUser,
				Message: fmt.Sprintf("turn %d", i),
				Files: []llm.File{{
					FileID:   fmt.Sprintf("f%02d", i),
					Name:     fmt.Sprintf("shot_%02d.png", i),
					MimeType: "image/png",
					Width:    16,
					Height:   16,
					Data:     imgData,
				}},
			})
			if i < n-1 {
				posts = append(posts, llm.Post{Role: llm.PostRoleBot, Message: fmt.Sprintf("reply %d", i)})
			}
		}
		return posts
	}

	omittedCount := func(posts []llm.Post, limits imageLimits) int {
		prepared := prepareRequestImages(posts, limits)
		n := 0
		for postIdx, post := range posts {
			for fileIdx := range post.Files {
				if prepared[postIdx][fileIdx].placeholder != "" {
					n++
				}
			}
		}
		return n
	}

	t.Run("count budget evicts in 25% chunks", func(t *testing.T) {
		limits := imageLimits{maxRequestImages: 20} // step = 5
		assert.Equal(t, 0, omittedCount(buildThread(20), limits), "at limit: no eviction")
		// Turns 21..25 all pin the cutoff at 5 omitted images so prefix messages 0..20 stay identical.
		for n := 21; n <= 25; n++ {
			assert.Equal(t, 5, omittedCount(buildThread(n), limits), "turn %d should stay pinned at 5 omitted", n)
		}
		// Turn 26 crosses the next chunk boundary and advances cutoff to 10.
		assert.Equal(t, 10, omittedCount(buildThread(26), limits))
	})

	t.Run("byte budget evicts in 25% chunks", func(t *testing.T) {
		// Each image is 400 base64 bytes; maxRequestBytes = 8000 (20 images), step = 2000 (5 images).
		limits := imageLimits{maxRequestBytes: 8000}
		assert.Equal(t, 0, omittedCount(buildThread(20), limits), "at byte limit: no eviction")
		for n := 21; n <= 25; n++ {
			assert.Equal(t, 5, omittedCount(buildThread(n), limits), "turn %d should stay pinned at 5 omitted", n)
		}
		assert.Equal(t, 10, omittedCount(buildThread(26), limits))
	})
}

// TestPerHopImageLimitsAcrossFallback verifies that each fallback hop enforces
// its own per-image byte cap and request-wide image budget rather than reusing
// the primary hop's shaped request.
func TestPerHopImageLimitsAcrossFallback(t *testing.T) {
	// 4.5 MiB raw -> 6 MiB base64: accepted by OpenAI (no per-image cap) and
	// Anthropic (10 MiB cap), rejected by Bedrock (5 MiB cap).
	const sixMiBRaw = 4500 * 1024
	sixMiB := paddedTestPNG(t, 16, 16, sixMiBRaw)
	sixMiBB64 := base64.StdEncoding.EncodeToString(sixMiB)
	require.Greater(t, len(sixMiBB64), bedrockMaxImageBase64Bytes)
	require.Less(t, len(sixMiBB64), anthropicMaxImageBase64Bytes)

	// Verify OpenAI primary keeps the 6 MiB image, while Azure (20 MiB cap, 10
	// image count cap) and Anthropic (10 MiB cap) apply their own rules on
	// fallback hops built from the same buffered request.
	small := encodeTestImage(t, "image/png", 8, 8)
	posts := make([]llm.Post, 0, 23)
	for i := range 11 {
		posts = append(posts, llm.Post{
			Role:    llm.PostRoleUser,
			Message: fmt.Sprintf("old %d", i),
			Files: []llm.File{{
				FileID:   fmt.Sprintf("hist-%02d", i),
				Name:     fmt.Sprintf("hist_%02d.png", i),
				MimeType: "image/png",
				Width:    8,
				Height:   8,
				Data:     small,
			}},
		})
		posts = append(posts, llm.Post{Role: llm.PostRoleBot, Message: fmt.Sprintf("ack %d", i)})
	}
	posts = append(posts, llm.Post{
		Role:    llm.PostRoleUser,
		Message: "current turn",
		Files: []llm.File{{
			FileID:   "cur-big",
			Name:     "cur_big.png",
			MimeType: "image/png",
			Width:    16,
			Height:   16,
			Data:     sixMiB,
		}},
	})

	openAIHop := captureHop{svc: llm.ServiceConfig{Type: llm.ServiceTypeOpenAI, DefaultModel: "gpt-4o"}}
	azureHop := captureHop{svc: llm.ServiceConfig{Type: llm.ServiceTypeAzure, DefaultModel: "gpt-4o"}}
	anthropicHop := captureHop{svc: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic, DefaultModel: "claude-sonnet-4-6"}}

	client, captures := newCaptureChain(t, []captureHop{openAIHop, azureHop, anthropicHop, localHop}, llm.BotConfig{})
	_, err := client.ChatCompletionNoStream(context.Background(), llm.CompletionRequest{Posts: posts})
	require.NoError(t, err)

	bodies := loadCaptures(captures)
	require.NotNil(t, bodies[0], "OpenAI primary must be called")
	require.NotNil(t, bodies[1], "Azure fallback must be called")
	require.NotNil(t, bodies[2], "Anthropic fallback must be called")

	openAIJSON, _ := json.Marshal(bodies[0])
	azureJSON, _ := json.Marshal(bodies[1])
	anthropicJSON, _ := json.Marshal(bodies[2])

	// OpenAI primary (1500 image budget) keeps all 12 images inline, including hist-00 and cur-big.
	assert.NotContains(t, string(openAIJSON), "Image omitted to fit request image budget")
	assert.Contains(t, string(openAIJSON), sixMiBB64)

	// Azure fallback (10-image budget, step=2) evicts oldest history images with descriptors while keeping cur-big.
	assert.Contains(t, string(azureJSON), "Image omitted to fit request image budget: hist_00.png (8x8, File ID: hist-00).")
	assert.Contains(t, string(azureJSON), sixMiBB64)

	// Anthropic fallback (100-image budget, 10 MiB per-image limit) keeps all 12 images inline!
	assert.NotContains(t, string(anthropicJSON), "Image omitted to fit request image budget")
	assert.Contains(t, string(anthropicJSON), sixMiBB64)

	// Also verify Bedrock's hop rules omit the 6 MiB image (> 5 MiB) via chatRequestForHop.
	bedrockLLM := &LLM{provider: schemas.Bedrock}
	bedrockMsgs, _ := bedrockLLM.chatRequestForHop(
		llm.CompletionRequest{Posts: posts},
		llm.LanguageModelConfig{Model: "anthropic.claude-sonnet-4-6"},
		schemas.Bedrock,
		"anthropic.claude-sonnet-4-6",
	)
	bedrockJSON, _ := json.Marshal(bedrockMsgs)
	assert.Contains(t, string(bedrockJSON), "Image omitted because its encoded size")
	assert.Contains(t, string(bedrockJSON), "cur_big.png")
	assert.NotContains(t, string(bedrockJSON), sixMiBB64)
}

// TestConversationOversizedImageEndToEnd wires conversation.BlocksToPost ->
// mmapi.WithFilePolicy -> bifrost.LLM against a mock Anthropic endpoint that
// rejects any image block exceeding Anthropic's 10 MiB base64 ceiling (the
// exact failure mode from Hub).
func TestConversationOversizedImageEndToEnd(t *testing.T) {
	// Exact Hub screenshot raw size: 7,909,754 bytes -> 10,546,340 base64 bytes (> 10,485,760).
	oversizedOriginal := paddedTestPNG(t, 16, 16, 7909754)
	require.Equal(t, 10546340, base64.StdEncoding.EncodedLen(len(oversizedOriginal)))
	smallPreviewJPEG := encodeTestImage(t, "image/jpeg", 16, 16)
	tallPreviewPNG := encodeTestImage(t, "image/png", 1, anthropicMaxImageDimension+1)

	const (
		channelID = "chan-1"
		userID    = "user-1"
		sessionID = "sess-1"
	)

	tests := []struct {
		name               string
		fileID             string
		fileInfo           *model.FileInfo
		setupMM            func(m *mmapimocks.MockClient)
		wantImageSent      bool
		wantSniffedMime    string
		wantTextContains   []string
		wantTextNotContain []string
	}{
		{
			name:   "oversized original with small preview sends preview inline with sniffed MIME",
			fileID: "img-with-preview",
			fileInfo: &model.FileInfo{
				Id:        "img-with-preview",
				ChannelId: channelID,
				Name:      "huge_screenshot.webp",
				MimeType:  "image/webp",
				Size:      int64(len(oversizedOriginal)),
				Width:     3840,
				Height:    2160,
			},
			setupMM: func(m *mmapimocks.MockClient) {
				m.On("HasPermissionToFileAction", sessionID, "img-with-preview", model.AccessControlPolicyActionDownloadFileAttachment).Return(true)
				m.On("GetFilePreview", "img-with-preview").Return(io.NopCloser(bytes.NewReader(smallPreviewJPEG)), nil)
			},
			wantImageSent:   true,
			wantSniffedMime: "image/jpeg",
		},
		{
			name:   "oversized original with no preview is omitted with placeholder and request succeeds",
			fileID: "img-no-preview",
			fileInfo: &model.FileInfo{
				Id:        "img-no-preview",
				ChannelId: channelID,
				Name:      "hub_screenshot.png",
				MimeType:  "image/png",
				Size:      int64(len(oversizedOriginal)),
				Width:     3840,
				Height:    2160,
			},
			setupMM: func(m *mmapimocks.MockClient) {
				m.On("HasPermissionToFileAction", sessionID, "img-no-preview", model.AccessControlPolicyActionDownloadFileAttachment).Return(true)
				m.On("GetFilePreview", "img-no-preview").Return(nil, mmapi.ErrFilePreviewNotFound)
				m.On("GetFile", "img-no-preview").Return(io.NopCloser(bytes.NewReader(oversizedOriginal)), nil)
			},
			wantImageSent: false,
			wantTextContains: []string{
				"Image omitted because its encoded size (10546340 bytes) exceeds the maximum allowed size of 10485760 bytes",
				"hub_screenshot.png",
				"3840x2160",
				"File ID: img-no-preview",
			},
		},
		{
			name:   "tall preview exceeding 8000px height is still omitted by dimension check",
			fileID: "img-tall-preview",
			fileInfo: &model.FileInfo{
				Id:        "img-tall-preview",
				ChannelId: channelID,
				Name:      "full_page.png",
				MimeType:  "image/png",
				Size:      int64(len(tallPreviewPNG)),
				Width:     1,
				Height:    anthropicMaxImageDimension + 1,
			},
			setupMM: func(m *mmapimocks.MockClient) {
				m.On("HasPermissionToFileAction", sessionID, "img-tall-preview", model.AccessControlPolicyActionDownloadFileAttachment).Return(true)
				m.On("GetFilePreview", "img-tall-preview").Return(io.NopCloser(bytes.NewReader(tallPreviewPNG)), nil)
			},
			wantImageSent: false,
			wantTextContains: []string{
				fmt.Sprintf("Image omitted because its dimensions (1x%d) exceed the maximum allowed size of %d pixels per dimension", anthropicMaxImageDimension+1, anthropicMaxImageDimension),
				"full_page.png",
				"File ID: img-tall-preview",
			},
		},
		{
			name:   "denied file policy never reads preview or original and never names the file",
			fileID: "img-denied",
			fileInfo: &model.FileInfo{
				Id:        "img-denied",
				ChannelId: channelID,
				Name:      "confidential_roadmap.png",
				MimeType:  "image/png",
				Size:      1024,
			},
			setupMM: func(m *mmapimocks.MockClient) {
				m.On("HasPermissionToFileAction", sessionID, "img-denied", model.AccessControlPolicyActionDownloadFileAttachment).Return(false)
			},
			wantImageSent:      false,
			wantTextContains:   []string{"An attachment here is not available to the requesting user"},
			wantTextNotContain: []string{"confidential_roadmap"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedBody map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, readErr := io.ReadAll(r.Body)
				if !assert.NoError(t, readErr) {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if !assert.NoError(t, json.Unmarshal(raw, &capturedBody)) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}

				// Simulate Anthropic's 10 MiB base64 image limit: reject if any
				// image block exceeds 10,485,760 base64 bytes.
				messages, _ := capturedBody["messages"].([]any)
				for _, m := range messages {
					msg, _ := m.(map[string]any)
					blocks, _ := msg["content"].([]any)
					for _, b := range blocks {
						block, _ := b.(map[string]any)
						if block["type"] != "image" {
							continue
						}
						src, _ := block["source"].(map[string]any)
						data, _ := src["data"].(string)
						if len(data) > anthropicMaxImageBase64Bytes {
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusBadRequest)
							fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":"image exceeds 10 MB maximum: %d bytes > %d bytes"}}`, len(data), anthropicMaxImageBase64Bytes)
							return
						}
					}
				}

				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-sonnet-4-6\",\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n")
				fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
				fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"All good.\"}}\n\n")
				fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
				fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
				fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			}))
			defer server.Close()

			mmMock := mmapimocks.NewMockClient(t)
			mmMock.On("HasPermissionToChannel", userID, channelID, model.PermissionReadChannelContent).Return(true).Maybe()
			mmMock.On("GetFileInfo", tt.fileID).Return(tt.fileInfo, nil).Maybe()
			tt.setupMM(mmMock)

			policyMM := mmapi.WithFilePolicy(mmMock, sessionID)
			post := conversation.BlocksToPost(
				[]conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: "Summarize this thread."},
					{Type: conversation.BlockTypeImage, FileID: tt.fileID, Filename: tt.fileInfo.Name, MimeType: tt.fileInfo.MimeType},
				},
				"user",
				conversation.PostConversionOptions{
					MMClient:     policyMM,
					UserID:       userID,
					EnableVision: true,
				},
			)

			modelClient, err := New(Config{
				Provider:     schemas.Anthropic,
				ServiceType:  llm.ServiceTypeAnthropic,
				APIKey:       "test-key",
				APIURL:       server.URL,
				DefaultModel: "claude-sonnet-4-6",
			})
			require.NoError(t, err)
			defer modelClient.Shutdown()

			reply, err := modelClient.ChatCompletionNoStream(context.Background(), llm.CompletionRequest{
				Posts: []llm.Post{post},
			})
			require.NoError(t, err)
			assert.Equal(t, "All good.", reply)
			require.NotNil(t, capturedBody)

			wireBytes, err := json.Marshal(capturedBody)
			require.NoError(t, err)
			wire := string(wireBytes)

			if tt.wantImageSent {
				assert.Contains(t, wire, `"type":"image"`)
				assert.Contains(t, wire, `"media_type":"`+tt.wantSniffedMime+`"`)
				mmMock.AssertNotCalled(t, "GetFile", mock.Anything)
			} else {
				assert.NotContains(t, wire, `"type":"image"`)
			}
			for _, want := range tt.wantTextContains {
				assert.Contains(t, wire, want)
			}
			for _, forbid := range tt.wantTextNotContain {
				assert.NotContains(t, strings.ToLower(wire), strings.ToLower(forbid))
			}
		})
	}
}
