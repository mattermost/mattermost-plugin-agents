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
	"strings"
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

	type capturedUpload struct {
		method           string
		auth             string
		atlassianToken   string
		contentType      string
		contentLength    int64
		transferEncoding []string
		filename         string
		extraField       string
		body             []byte
	}

	successTests := []struct {
		name         string
		fileName     string
		fileBytes    []byte
		respStatus   int
		respBody     string
		args         func(srvURL, fileID string) UploadFileToURLArgs
		wantMethod   string
		wantFilename string
		check        func(t *testing.T, got capturedUpload)
	}{
		{
			name:       "multipart POST uploads file bytes and returns remote response JSON",
			fileName:   "bug-shot.png",
			fileBytes:  pngBytes,
			respStatus: http.StatusCreated,
			respBody:   `{"fileId":"media-999"}`,
			args: func(srvURL, fileID string) UploadFileToURLArgs {
				return UploadFileToURLArgs{
					FileID:     fileID,
					URL:        srvURL + "/upload",
					Mode:       "multipart",
					FormField:  "media",
					FormFields: map[string]string{"collection": "jira-123"},
					Headers: map[string]string{
						"Authorization":     "Bearer secret-media-token",
						"X-Atlassian-Token": "no-check",
					},
				}
			},
			wantMethod:   http.MethodPost,
			wantFilename: "bug-shot.png",
			check: func(t *testing.T, got capturedUpload) {
				assert.Equal(t, "Bearer secret-media-token", got.auth)
				assert.Equal(t, "no-check", got.atlassianToken)
				assert.Equal(t, "bug-shot.png", got.filename)
				assert.Equal(t, "jira-123", got.extraField)
				assert.Equal(t, pngBytes, got.body)
				assert.Positive(t, got.contentLength, "multipart upload must send an explicit Content-Length")
			},
		},
		{
			name:       "binary PUT uploads raw bytes with file MIME type",
			fileName:   "shot.png",
			fileBytes:  pngBytes,
			respStatus: http.StatusOK,
			respBody:   `{"id":"bin-42"}`,
			args: func(srvURL, fileID string) UploadFileToURLArgs {
				return UploadFileToURLArgs{FileID: fileID, URL: srvURL + "/file/binary", Method: "PUT", Mode: "binary"}
			},
			wantMethod:   http.MethodPut,
			wantFilename: "shot.png",
			check: func(t *testing.T, got capturedUpload) {
				assert.Equal(t, "image/png", got.contentType)
				assert.Equal(t, pngBytes, got.body)
				assert.Equal(t, int64(len(pngBytes)), got.contentLength, "binary upload must send exact Content-Length")
			},
		},
		{
			name:       "zero-byte binary POST sends explicit Content-Length 0 without chunked framing",
			fileName:   "empty.bin",
			fileBytes:  []byte{},
			respStatus: http.StatusOK,
			respBody:   `{"id":"empty-1"}`,
			args: func(srvURL, fileID string) UploadFileToURLArgs {
				return UploadFileToURLArgs{FileID: fileID, URL: srvURL + "/file/binary", Method: "POST", Mode: "binary"}
			},
			wantMethod:   http.MethodPost,
			wantFilename: "empty.bin",
			check: func(t *testing.T, got capturedUpload) {
				assert.Empty(t, got.body)
				assert.Equal(t, int64(0), got.contentLength, "zero-byte binary upload must send Content-Length: 0")
			},
		},
	}

	for _, tt := range successTests {
		t.Run(tt.name, func(t *testing.T) {
			var got capturedUpload
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got.method = r.Method
				got.auth = r.Header.Get("Authorization")
				got.atlassianToken = r.Header.Get("X-Atlassian-Token")
				got.contentType = r.Header.Get("Content-Type")
				got.contentLength = r.ContentLength
				got.transferEncoding = r.TransferEncoding
				if strings.HasPrefix(got.contentType, "multipart/") {
					if !assert.NoError(t, r.ParseMultipartForm(1<<20)) {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					got.extraField = r.FormValue("collection")
					f, hdr, err := r.FormFile("media")
					if !assert.NoError(t, err) {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					defer f.Close()
					got.filename = hdr.Filename
					got.body, _ = io.ReadAll(f)
				} else {
					got.body, _ = io.ReadAll(r.Body)
				}
				w.WriteHeader(tt.respStatus)
				_, _ = w.Write([]byte(tt.respBody))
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
				Name:      tt.fileName,
				MimeType:  "image/png",
				Size:      int64(len(tt.fileBytes)),
			}, nil).Once()
			mm.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannel).Return(true).Once()
			mm.EXPECT().GetFile(fileID).Return(io.NopCloser(bytes.NewReader(tt.fileBytes)), nil).Once()

			llmCtx := llm.NewContext()
			llmCtx.RequestingUser = &model.User{Id: userID}
			llmCtx.AddAllowedUploadHosts(parsed.Hostname())

			tool := NewUploadFileToURLTool(mm, srv.Client(), allowRemoteMCP)
			assert.False(t, tool.AutoExecute, "UploadFileToURL must never auto-execute")

			resText, err := tool.Resolver(auth.WithSessionID(t.Context(), sessionID), llmCtx, uploadArgsGetter(t, tt.args(srv.URL, fileID)))
			require.NoError(t, err)

			var out UploadFileToURLResult
			require.NoError(t, json.Unmarshal([]byte(resText), &out))
			assert.Equal(t, tt.respStatus, out.Status)
			assert.Equal(t, parsed.Hostname(), out.Host)
			assert.Equal(t, tt.wantFilename, out.FileName)
			assert.Equal(t, int64(len(tt.fileBytes)), out.BytesUploaded)
			assert.Equal(t, tt.respBody, out.ResponseBody)

			assert.Equal(t, tt.wantMethod, got.method)
			assert.Empty(t, got.transferEncoding, "upload must not use chunked transfer encoding")
			tt.check(t, got)
		})
	}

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

		paddedContentTypeKey := " content-type "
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
				name:        "blocks invalid method without echoing rejected text",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Method: "SECRET_METHOD_SENTINEL"},
				wantMsgPart: "unsupported method",
				notContains: "SECRET_METHOD_SENTINEL",
			},
			{
				name:        "blocks invalid mode without echoing rejected text",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Mode: "SECRET_MODE_SENTINEL"},
				wantMsgPart: "unsupported mode",
				notContains: "SECRET_MODE_SENTINEL",
			},
			{
				name:        "blocks duplicate headers after case/whitespace normalization",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Mode: "binary", Headers: map[string]string{"Content-Type": "image/png", paddedContentTypeKey: "text/plain"}},
				wantMsgPart: "duplicate header",
			},
			{
				name:        "blocks forbidden Host header override",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Headers: map[string]string{"Host": "evil.example.com"}},
				wantMsgPart: "cannot be overridden",
			},
			{
				name:        "blocks CRLF header injection without echoing header name",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Headers: map[string]string{"X-SECRET-HDR": "a\r\nEvil: b"}},
				wantMsgPart: "invalid header",
				notContains: "X-SECRET-HDR",
			},
			{
				name:        "blocks CRLF in multipart form_field",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Mode: "multipart", FormField: "file\"\r\nX-Injected: 1"},
				wantMsgPart: "form_field",
			},
			{
				name:        "blocks quote in multipart form_fields key without echoing key",
				allowHost:   true,
				sessionID:   sessionID,
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Mode: "multipart", FormFields: map[string]string{"SECRET\"FIELD": "v"}},
				wantMsgPart: "invalid multipart form field name",
				notContains: "SECRET\"FIELD",
			},
			{
				name:      "blocks oversized multipart form_fields even for small files",
				allowHost: true,
				sessionID: sessionID,
				setupMM: func(m *mmapimocks.MockClient) {
					m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Times(2)
					m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, ChannelId: channelID, Name: "tiny.png", Size: int64(len(pngBytes))}, nil).Once()
					m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannel).Return(true).Once()
					m.EXPECT().GetFile(fileID).Return(io.NopCloser(bytes.NewReader(pngBytes)), nil).Once()
				},
				args:        UploadFileToURLArgs{FileID: fileID, URL: redirectSrv.URL + "/upload", Mode: "multipart", FormFields: map[string]string{"blob": strings.Repeat("x", uploadFileToURLMaxMultipartOverhead+1)}},
				wantMsgPart: "multipart form fields exceed maximum size",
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

	transportTests := []struct {
		name       string
		newServer  func() *httptest.Server
		closeFirst bool
		path       string
		secret     string
	}{
		{
			name: "closed server redacts presigned query token",
			newServer: func() *httptest.Server {
				return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
				}))
			},
			closeFirst: true,
			path:       "/upload?token=PRESIGNED_SECRET_TOKEN",
			secret:     "PRESIGNED_SECRET_TOKEN",
		},
		{
			name: "malformed redirect Location is not echoed",
			newServer: func() *httptest.Server {
				return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Location", "http://[::1/UPSTREAM_SECRET_LOCATION")
					w.WriteHeader(http.StatusFound)
				}))
			},
			path:   "/upload",
			secret: "UPSTREAM_SECRET_LOCATION",
		},
	}

	for _, tt := range transportTests {
		t.Run("transport error: "+tt.name, func(t *testing.T) {
			srv := tt.newServer()
			srvURL := srv.URL
			client := srv.Client()
			if tt.closeFirst {
				srv.Close()
			} else {
				defer srv.Close()
			}

			parsed, err := url.Parse(srvURL)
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

			tool := NewUploadFileToURLTool(mm, client, allowRemoteMCP)
			msg, callErr := tool.Resolver(auth.WithSessionID(t.Context(), sessionID), llmCtx, uploadArgsGetter(t, UploadFileToURLArgs{
				FileID: fileID,
				URL:    srvURL + tt.path,
			}))
			require.Error(t, callErr)
			assert.NotContains(t, msg, tt.secret)
			assert.NotContains(t, callErr.Error(), tt.secret)
		})
	}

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

		// Scoped channel turns auto-run built-ins, so the approval-only upload tool is omitted.
		scopedCtx := llm.NewContext()
		scopedCtx.RequestingUser = &model.User{Id: userID}
		scopedCtx.ToolCatalog.InteractiveUserPresent = true
		scopedCtx.ToolCatalog.ScopedTurn = &llm.ScopedTurn{}
		assert.False(t, hasToolNamed(provider.GetTools(nil, scopedCtx), UploadFileToURLToolName))

		previewCtx := llm.NewContext()
		previewCtx.RequestingUser = &model.User{Id: userID}
		previewCtx.ToolCatalog.InteractiveUserPresent = true
		previewCtx.ToolCatalog.ScopedPreview = true
		assert.False(t, hasToolNamed(provider.GetTools(nil, previewCtx), UploadFileToURLToolName))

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
