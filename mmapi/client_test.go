// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mmapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sampleKVValue struct {
	A string `json:"a"`
	B int    `json:"b"`
}

func newTestClient(api *plugintest.API) *client {
	pluginAPI := pluginapi.NewClient(api, nil)
	return &client{
		PostService:          pluginAPI.Post,
		UserService:          pluginAPI.User,
		FrontendService:      pluginAPI.Frontend,
		ConfigurationService: pluginAPI.Configuration,
		pluginAPI:            pluginAPI,
	}
}

func TestKVGet_MissingKeyReturnsErrKVNotFound(t *testing.T) {
	mockAPI := &plugintest.API{}
	mockAPI.On("KVGet", "missing-key").Return(nil, nil).Once()

	c := newTestClient(mockAPI)

	var dest sampleKVValue
	err := c.KVGet("missing-key", &dest)

	require.ErrorIs(t, err, ErrKVNotFound)
	require.Equal(t, sampleKVValue{}, dest)
	mockAPI.AssertExpectations(t)
}

func TestKVGet_PresentKeyUnmarshals(t *testing.T) {
	mockAPI := &plugintest.API{}
	mockAPI.On("KVGet", "present").Return([]byte(`{"a":"hello","b":42}`), nil).Once()

	c := newTestClient(mockAPI)

	var dest sampleKVValue
	err := c.KVGet("present", &dest)

	require.NoError(t, err)
	require.Equal(t, sampleKVValue{A: "hello", B: 42}, dest)
	mockAPI.AssertExpectations(t)
}

func TestKVGet_BytesPassthrough(t *testing.T) {
	raw := []byte(`raw-payload`)

	mockAPI := &plugintest.API{}
	mockAPI.On("KVGet", "bytes").Return(raw, nil).Once()

	c := newTestClient(mockAPI)

	var dest []byte
	err := c.KVGet("bytes", &dest)

	require.NoError(t, err)
	require.Equal(t, raw, dest)
	mockAPI.AssertExpectations(t)
}

func TestKVGet_BytesPassthroughMissingKey(t *testing.T) {
	mockAPI := &plugintest.API{}
	mockAPI.On("KVGet", "bytes-missing").Return(nil, nil).Once()

	c := newTestClient(mockAPI)

	var dest []byte
	err := c.KVGet("bytes-missing", &dest)

	require.ErrorIs(t, err, ErrKVNotFound)
	require.Nil(t, dest)
	mockAPI.AssertExpectations(t)
}

func TestKVGet_UnmarshalErrorWrapsKey(t *testing.T) {
	mockAPI := &plugintest.API{}
	mockAPI.On("KVGet", "bad-json").Return([]byte(`{not json`), nil).Once()

	c := newTestClient(mockAPI)

	var dest sampleKVValue
	err := c.KVGet("bad-json", &dest)

	require.Error(t, err)
	require.NotErrorIs(t, err, ErrKVNotFound)
	require.Contains(t, err.Error(), "bad-json", "key should appear in the error to aid debugging")
	var syntaxErr *json.SyntaxError
	require.ErrorAs(t, err, &syntaxErr, "underlying json decode error must survive the %w wrap")
	mockAPI.AssertExpectations(t)
}

func TestKVGet_UnderlyingErrorPropagates(t *testing.T) {
	appErr := model.NewAppError("KVGet", "boom", nil, "db down", 500)

	mockAPI := &plugintest.API{}
	mockAPI.On("KVGet", "db-error").Return(nil, appErr).Once()

	c := newTestClient(mockAPI)

	var dest sampleKVValue
	err := c.KVGet("db-error", &dest)

	require.Error(t, err)
	require.NotErrorIs(t, err, ErrKVNotFound)
	var got *model.AppError
	require.ErrorAs(t, err, &got, "underlying *model.AppError must survive the wrapper")
	require.Equal(t, http.StatusInternalServerError, got.StatusCode)
	require.Contains(t, err.Error(), "db down")
	mockAPI.AssertExpectations(t)
}

func TestIsKVNotFound(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil is not a not-found",
			err:  nil,
			want: false,
		},
		{
			name: "sentinel itself",
			err:  ErrKVNotFound,
			want: true,
		},
		{
			name: "wrapped sentinel",
			err:  fmt.Errorf("oauth load: %w", ErrKVNotFound),
			want: true,
		},
		{
			name: "string-equal but not the sentinel",
			err:  errors.New("kv key not found"),
			want: false,
		},
		{
			name: "unrelated error",
			err:  errors.New("boom"),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, IsKVNotFound(tt.err))
		})
	}
}

// Pins upstream pluginapi.KV.Get's missing-key contract directly (skipping
// the mmapi wrapper). If upstream ever stops returning (nil, nil) for a
// missing key, this test breaks immediately — independent of our wrapper.
func TestUpstreamPluginAPIMissingKeyContract(t *testing.T) {
	mockAPI := &plugintest.API{}
	mockAPI.On("KVGet", "never-set").Return(nil, nil).Once()

	pluginAPI := pluginapi.NewClient(mockAPI, nil)

	var raw []byte
	err := pluginAPI.KV.Get("never-set", &raw)

	require.NoError(t, err, "upstream signals missing via nil err, not an error")
	require.Empty(t, raw, "upstream signals missing via empty bytes")
}

func TestIsNotFoundForGetPost(t *testing.T) {
	tests := []struct {
		name   string
		apiErr *model.AppError
		want   bool
	}{
		{name: "post does not exist", apiErr: model.NewAppError("GetPost", "app.post.get.app_error", nil, "", http.StatusNotFound), want: true},
		{name: "post lookup fails", apiErr: model.NewAppError("GetPost", "app.post.get.app_error", nil, "", http.StatusInternalServerError)},
		{name: "requester may not read the post", apiErr: model.NewAppError("GetPost", "api.context.permissions.app_error", nil, "", http.StatusForbidden)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI := &plugintest.API{}
			mockAPI.On("GetPost", "post-id").Return(nil, tc.apiErr).Once()

			_, err := newTestClient(mockAPI).GetPost("post-id")

			require.Error(t, err)
			require.Equal(t, tc.want, IsNotFound(err))
			require.Equal(t, tc.want, IsNotFound(fmt.Errorf("wrapped: %w", err)))
		})
	}
}

func TestGetFilePreview(t *testing.T) {
	tests := []struct {
		name           string
		setup          func(api *plugintest.API)
		wantData       string
		wantErr        error
		wantNotPreview bool
	}{
		{
			name: "reads preview bytes via PreviewPath",
			setup: func(api *plugintest.API) {
				api.On("GetFileInfo", "file1").Return(&model.FileInfo{
					Id:          "file1",
					PreviewPath: "2026/01/01/file1_preview.jpg",
				}, nil).Once()
				api.On("ReadFile", "2026/01/01/file1_preview.jpg").Return([]byte("PREVIEW-BYTES"), nil).Once()
			},
			wantData: "PREVIEW-BYTES",
		},
		{
			name: "empty PreviewPath returns ErrFilePreviewNotFound without reading storage",
			setup: func(api *plugintest.API) {
				api.On("GetFileInfo", "file1").Return(&model.FileInfo{
					Id:          "file1",
					PreviewPath: "",
				}, nil).Once()
			},
			wantErr: ErrFilePreviewNotFound,
		},
		{
			name: "missing preview object in storage returns ErrFilePreviewNotFound",
			setup: func(api *plugintest.API) {
				api.On("GetFileInfo", "file1").Return(&model.FileInfo{
					Id:          "file1",
					PreviewPath: "2026/01/01/missing_preview.jpg",
				}, nil).Once()
				api.On("ReadFile", "2026/01/01/missing_preview.jpg").Return(
					nil,
					model.NewAppError("ReadFile", "api.file.read_file.app_error", nil, "not found", http.StatusNotFound),
				).Once()
			},
			wantErr: ErrFilePreviewNotFound,
		},
		{
			name: "storage 500 error propagates instead of turning into ErrFilePreviewNotFound",
			setup: func(api *plugintest.API) {
				api.On("GetFileInfo", "file1").Return(&model.FileInfo{
					Id:          "file1",
					PreviewPath: "2026/01/01/file1_preview.jpg",
				}, nil).Once()
				api.On("ReadFile", "2026/01/01/file1_preview.jpg").Return(
					nil,
					model.NewAppError("ReadFile", "api.file.read_file.app_error", nil, "s3 outage", http.StatusInternalServerError),
				).Once()
			},
			wantNotPreview: true,
		},
		{
			name: "GetFileInfo error propagates without calling ReadFile",
			setup: func(api *plugintest.API) {
				api.On("GetFileInfo", "file1").Return(
					nil,
					model.NewAppError("GetFileInfo", "app.file_info.get.app_error", nil, "db down", http.StatusInternalServerError),
				).Once()
			},
			wantNotPreview: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockAPI := &plugintest.API{}
			tt.setup(mockAPI)

			reader, err := newTestClient(mockAPI).GetFilePreview("file1")
			switch {
			case tt.wantErr != nil:
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, reader)
			case tt.wantNotPreview:
				require.Error(t, err)
				assert.NotErrorIs(t, err, ErrFilePreviewNotFound)
				assert.Nil(t, reader)
			default:
				require.NoError(t, err)
				require.NotNil(t, reader)
				data, readErr := io.ReadAll(reader)
				require.NoError(t, readErr)
				require.NoError(t, reader.Close())
				assert.Equal(t, tt.wantData, string(data))
			}
			mockAPI.AssertExpectations(t)
		})
	}
}
