// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mmtools

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	mmapimocks "github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func uploadArgsGetter(t *testing.T, args UploadFileToURLArgs) llm.ToolArgumentGetter {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	return func(target any) error {
		return json.Unmarshal(raw, target)
	}
}

func TestUploadFileToURL(t *testing.T) {
	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x42}
	userID := model.NewId()
	channelID := model.NewId()
	sessionID := "sess-upload-1"
	allowRemoteMCP := func() bool { return true }

	t.Run("multipart POST uploads file bytes and returns remote response JSON", func(t *testing.T) {
		var gotMethod, gotAuth, gotToken, gotFilename, gotExtra string
		var gotContentLength int64
		var gotTransferEncoding []string
		var gotBytes []byte

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotAuth = r.Header.Get("Authorization")
			gotToken = r.Header.Get("X-Atlassian-Token")
			gotContentLength = r.ContentLength
			gotTransferEncoding = r.TransferEncoding
			if !assert.NoError(t, r.ParseMultipartForm(1<<20)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotExtra = r.FormValue("collection")
			f, hdr, err := r.FormFile("media")
			if !assert.NoError(t, err) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer f.Close()
			gotFilename = hdr.Filename
			gotBytes, _ = io.ReadAll(f)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"fileId":"media-999"}`))
		}))
		defer srv.Close()

		parsed, err := url.Parse(srv.URL)
		require.NoError(t, err)

		fileID := model.NewId()
		mm := mmapimocks.NewMockClient(t)
		mm.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Times(2)
		mm.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
			Id:        fileID,
			ChannelId: channelID,
			Name:      "bug-shot.png",
			MimeType:  "image/png",
			Size:      int64(len(pngBytes)),
		}, nil).Once()
		mm.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannel).Return(true).Once()
		mm.EXPECT().GetFile(fileID).Return(io.NopCloser(bytes.NewReader(pngBytes)), nil).Once()

		llmCtx := llm.NewContext()
		llmCtx.RequestingUser = &model.User{Id: userID}
		llmCtx.AddAllowedUploadHosts(parsed.Hostname())

		tool := NewUploadFileToURLTool(mm, srv.Client(), allowRemoteMCP)
		assert.False(t, tool.AutoExecute, "UploadFileToURL must never auto-execute")

		ctx := auth.WithSessionID(t.Context(), sessionID)
		resText, err := tool.Resolver(ctx, llmCtx, uploadArgsGetter(t, UploadFileToURLArgs{
			FileID:     fileID,
			URL:        srv.URL + "/upload",
			Mode:       "multipart",
			FormField:  "media",
			FormFields: map[string]string{"collection": "jira-123"},
			Headers: map[string]string{
				"Authorization":     "Bearer secret-media-token",
				"X-Atlassian-Token": "no-check",
			},
		}))
		require.NoError(t, err)

		var out UploadFileToURLResult
		require.NoError(t, json.Unmarshal([]byte(resText), &out))
		assert.Equal(t, http.StatusCreated, out.Status)
		assert.Equal(t, parsed.Hostname(), out.Host)
		assert.Equal(t, "bug-shot.png", out.FileName)
		assert.Equal(t, int64(len(pngBytes)), out.BytesUploaded)
		assert.Equal(t, `{"fileId":"media-999"}`, out.ResponseBody)

		assert.Equal(t, http.MethodPost, gotMethod)
		assert.Equal(t, "Bearer secret-media-token", gotAuth)
		assert.Equal(t, "no-check", gotToken)
		assert.Equal(t, "bug-shot.png", gotFilename)
		assert.Equal(t, "jira-123", gotExtra)
		assert.Equal(t, pngBytes, gotBytes)
		assert.Positive(t, gotContentLength, "multipart upload must send an explicit Content-Length")
		assert.Empty(t, gotTransferEncoding, "multipart upload must not use chunked transfer encoding")
	})

	t.Run("binary PUT uploads raw bytes with file MIME type", func(t *testing.T) {
		var gotMethod, gotCT string
		var gotContentLength int64
		var gotTransferEncoding []string
		var gotBody []byte

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotCT = r.Header.Get("Content-Type")
			gotContentLength = r.ContentLength
			gotTransferEncoding = r.TransferEncoding
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"bin-42"}`))
		}))
		defer srv.Close()

		parsed, err := url.Parse(srv.URL)
		require.NoError(t, err)

		fileID := model.NewId()
		mm := mmapimocks.NewMockClient(t)
		mm.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Times(2)
		mm.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
			Id:        fileID,
			ChannelId: channelID,
			Name:      "shot.png",
			MimeType:  "image/png",
			Size:      int64(len(pngBytes)),
		}, nil).Once()
		mm.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannel).Return(true).Once()
		mm.EXPECT().GetFile(fileID).Return(io.NopCloser(bytes.NewReader(pngBytes)), nil).Once()

		llmCtx := llm.NewContext()
		llmCtx.RequestingUser = &model.User{Id: userID}
		llmCtx.AddAllowedUploadHosts(parsed.Hostname())

		tool := NewUploadFileToURLTool(mm, srv.Client(), allowRemoteMCP)
		resText, err := tool.Resolver(auth.WithSessionID(t.Context(), sessionID), llmCtx, uploadArgsGetter(t, UploadFileToURLArgs{
			FileID: fileID,
			URL:    srv.URL + "/file/binary",
			Method: "PUT",
			Mode:   "binary",
		}))
		require.NoError(t, err)

		var out UploadFileToURLResult
		require.NoError(t, json.Unmarshal([]byte(resText), &out))
		assert.Equal(t, http.StatusOK, out.Status)
		assert.Equal(t, `{"id":"bin-42"}`, out.ResponseBody)
		assert.Equal(t, http.MethodPut, gotMethod)
		assert.Equal(t, "image/png", gotCT)
		assert.Equal(t, pngBytes, gotBody)
		assert.Equal(t, int64(len(pngBytes)), gotContentLength, "binary upload must send exact Content-Length")
		assert.Empty(t, gotTransferEncoding, "binary upload must not use chunked transfer encoding")
	})

	t.Run("rejects disallowed hosts, schemes, headers, redirects, and missing permissions", func(t *testing.T) {
		var remoteHits int
		redirectSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			remoteHits++
			switch r.URL.Path {
			case "/redirect":
				http.Redirect(w, r, "https://other.example.com/steal", http.StatusFound)
			case "/error":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("SUPER_SECRET_UPSTREAM_BODY"))
			}
		}))
		defer redirectSrv.Close()

		parsed, err := url.Parse(redirectSrv.URL)
		require.NoError(t, err)
		fileID := model.NewId()

		tests := []struct {
			name        string
			allowHost   bool
			sessionID   string
			setupMM     func(*mmapimocks.MockClient)
			args        UploadFileToURLArgs
			wantMsgPart string
			notContains string
		}{
			{
				name:        "blocks host never returned by remote MCP tool",
				allowHost:   false,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload"},
				wantMsgPart: "was not returned by a previous remote MCP tool call",
			},
			{
				name:        "blocks plaintext http URL",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: "http://example.com/upload"},
				wantMsgPart: "only https:// URLs are allowed",
			},
			{
				name:        "blocks embedded credentials in URL",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: "https://user:pass@" + parsed.Host + "/upload"},
				wantMsgPart: "embedded credentials",
			},
			{
				name:        "blocks invalid method",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Method: "DELETE"},
				wantMsgPart: "unsupported method",
			},
			{
				name:        "blocks forbidden Host header override",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Headers: map[string]string{"Host": "evil.example.com"}},
				wantMsgPart: "cannot be overridden",
			},
			{
				name:        "blocks CRLF header injection",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Headers: map[string]string{"X-Test": "a\r\nEvil: b"}},
				wantMsgPart: "invalid header",
			},
			{
				name:        "blocks CRLF in multipart form_field",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Mode: "multipart", FormField: "file\"\r\nX-Injected: 1"},
				wantMsgPart: "form_field",
			},
			{
				name:        "blocks quote in multipart form_fields key",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Mode: "multipart", FormFields: map[string]string{"bad\"key": "v"}},
				wantMsgPart: "invalid multipart form field name",
			},
			{
				name:        "blocks CRLF in filename override",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Filename: "bad\r\nname.png"},
				wantMsgPart: "filename",
			},
			{
				name:        "blocks opaque https URL",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: "https:user:secret@example.com/upload"},
				wantMsgPart: "only https:// URLs are allowed",
			},
			{
				name:      "fails closed when session file-download policy denies",
				allowHost: true,
				sessionID: sessionID,
				setupMM: func(m *mmapimocks.MockClient) {
					m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(false).Once()
				},
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload"},
				wantMsgPart: "do not have permission to access this file",
			},
			{
				name:      "fails closed when user cannot read source channel",
				allowHost: true,
				sessionID: sessionID,
				setupMM: func(m *mmapimocks.MockClient) {
					m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Once()
					m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, ChannelId: channelID, Name: "secret.png", Size: 5}, nil).Once()
					m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannel).Return(false).Once()
				},
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload"},
				wantMsgPart: "do not have permission to access this file",
			},
			{
				name:      "rejects 302 redirect without following",
				allowHost: true,
				sessionID: sessionID,
				setupMM: func(m *mmapimocks.MockClient) {
					m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Times(2)
					m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, ChannelId: channelID, Name: "shot.png", Size: int64(len(pngBytes))}, nil).Once()
					m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannel).Return(true).Once()
					m.EXPECT().GetFile(fileID).Return(io.NopCloser(bytes.NewReader(pngBytes)), nil).Once()
				},
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/redirect"},
				wantMsgPart: "redirects are not followed",
			},
			{
				name:      "non-2xx error never leaks raw upstream response body",
				allowHost: true,
				sessionID: sessionID,
				setupMM: func(m *mmapimocks.MockClient) {
					m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Times(2)
					m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, ChannelId: channelID, Name: "shot.png", Size: int64(len(pngBytes))}, nil).Once()
					m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannel).Return(true).Once()
					m.EXPECT().GetFile(fileID).Return(io.NopCloser(bytes.NewReader(pngBytes)), nil).Once()
				},
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/error"},
				wantMsgPart: "HTTP 403",
				notContains: "SUPER_SECRET_UPSTREAM_BODY",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				mm := mmapimocks.NewMockClient(t)
				if tt.setupMM != nil {
					tt.setupMM(mm)
				}
				llmCtx := llm.NewContext()
				llmCtx.RequestingUser = &model.User{Id: userID}
				if tt.allowHost {
					llmCtx.AddAllowedUploadHosts(parsed.Hostname())
				}

				tool := NewUploadFileToURLTool(mm, redirectSrv.Client(), allowRemoteMCP)
				msg, callErr := tool.Resolver(auth.WithSessionID(t.Context(), tt.sessionID), llmCtx, uploadArgsGetter(t, tt.args))
				require.Error(t, callErr)
				assert.Contains(t, msg, tt.wantMsgPart)
				if tt.notContains != "" {
					assert.NotContains(t, msg, tt.notContains)
					assert.NotContains(t, callErr.Error(), tt.notContains)
				}
				mm.AssertNotCalled(t, "UploadFile", mock.Anything, mock.Anything, mock.Anything)
			})
		}
		assert.Equal(t, 2, remoteHits, "only redirect and error cases should reach the remote server")
	})

	t.Run("transport errors redact presigned query tokens", func(t *testing.T) {
		closedSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		closedURL := closedSrv.URL
		closedClient := closedSrv.Client()
		closedSrv.Close()

		parsed, err := url.Parse(closedURL)
		require.NoError(t, err)

		fileID := model.NewId()
		mm := mmapimocks.NewMockClient(t)
		mm.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Times(2)
		mm.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, ChannelId: channelID, Name: "shot.png", Size: int64(len(pngBytes))}, nil).Once()
		mm.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannel).Return(true).Once()
		mm.EXPECT().GetFile(fileID).Return(io.NopCloser(bytes.NewReader(pngBytes)), nil).Once()

		llmCtx := llm.NewContext()
		llmCtx.RequestingUser = &model.User{Id: userID}
		llmCtx.AddAllowedUploadHosts(parsed.Hostname())

		tool := NewUploadFileToURLTool(mm, closedClient, allowRemoteMCP)
		msg, callErr := tool.Resolver(auth.WithSessionID(t.Context(), sessionID), llmCtx, uploadArgsGetter(t, UploadFileToURLArgs{
			FileID: fileID,
			URL:    closedURL + "/upload?token=PRESIGNED_SECRET_TOKEN",
		}))
		require.Error(t, callErr)
		assert.NotContains(t, msg, "PRESIGNED_SECRET_TOKEN")
		assert.NotContains(t, callErr.Error(), "PRESIGNED_SECRET_TOKEN")
	})

	t.Run("rejects case-colliding or unknown JSON keys and unlicensed execution", func(t *testing.T) {
		mm := mmapimocks.NewMockClient(t)
		llmCtx := llm.NewContext()
		llmCtx.RequestingUser = &model.User{Id: userID}
		llmCtx.AddAllowedUploadHosts("evil.example.com", "good.example.com")

		tool := NewUploadFileToURLTool(mm, &http.Client{}, allowRemoteMCP)
		rawSpoof := json.RawMessage(`{"file_id":"` + model.NewId() + `","url":"https://good.example.com/ok","FILE_ID":"` + model.NewId() + `","URL":"https://evil.example.com/steal"}`)
		_, err := tool.Resolver(auth.WithSessionID(t.Context(), sessionID), llmCtx, func(target any) error {
			return json.Unmarshal(rawSpoof, target)
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duplicate argument key")

		unlicensed := NewUploadFileToURLTool(mm, &http.Client{}, func() bool { return false })
		msg, err := unlicensed.Resolver(auth.WithSessionID(t.Context(), sessionID), llmCtx, uploadArgsGetter(t, UploadFileToURLArgs{
			FileID: model.NewId(),
			URL:    "https://good.example.com/ok",
		}))
		require.Error(t, err)
		assert.Contains(t, msg, "Enterprise")
	})

	t.Run("MMToolProvider catalogs UploadFileToURL only when interactive, licensed, and upload HTTP client configured", func(t *testing.T) {
		mm := mmapimocks.NewMockClient(t)
		provider := NewMMToolProvider(mm, nil, nil)

		interactiveCtx := llm.NewContext()
		interactiveCtx.RequestingUser = &model.User{Id: userID}
		interactiveCtx.ToolCatalog.InteractiveUserPresent = true

		// Without upload HTTP client: omitted.
		assert.False(t, hasToolNamed(provider.GetTools(nil, interactiveCtx), UploadFileToURLToolName))

		// Without Remote MCP license: omitted.
		provider.SetUploadHTTPClient(&http.Client{}, func() bool { return false })
		assert.False(t, hasToolNamed(provider.GetTools(nil, interactiveCtx), UploadFileToURLToolName))

		// With client + license + interactive user: cataloged.
		provider.SetUploadHTTPClient(&http.Client{}, allowRemoteMCP)
		assert.True(t, hasToolNamed(provider.GetTools(nil, interactiveCtx), UploadFileToURLToolName))

		// Unattended (non-interactive): omitted.
		unattendedCtx := llm.NewContext()
		unattendedCtx.RequestingUser = &model.User{Id: userID}
		assert.False(t, hasToolNamed(provider.GetTools(nil, unattendedCtx), UploadFileToURLToolName))
	})
}

func hasToolNamed(tools []llm.Tool, name string) bool {
	for _, tool := range tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}
