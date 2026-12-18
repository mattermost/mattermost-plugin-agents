// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mmapi_test

import (
	"io"
	"strings"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type stubFileActionPermAPI struct {
	allow bool
	calls int
}

func (s *stubFileActionPermAPI) HasPermissionToFileAction(_, _, _ string) bool {
	s.calls++
	return s.allow
}

func TestWithFilePolicyDeniesAdminReads(t *testing.T) {
	sessionID := model.NewId()
	fileID := model.NewId()

	inner := mocks.NewMockClient(t)
	inner.On(
		"HasPermissionToFileAction",
		sessionID,
		fileID,
		model.AccessControlPolicyActionDownloadFileAttachment,
	).Return(false)

	mm := mmapi.WithFilePolicy(inner, sessionID)

	_, err := mm.GetFileInfo(fileID)
	require.ErrorIs(t, err, mmapi.ErrFileActionForbidden)

	_, err = mm.GetFile(fileID)
	require.ErrorIs(t, err, mmapi.ErrFileActionForbidden)

	_, err = mm.GetFilePreview(fileID)
	require.ErrorIs(t, err, mmapi.ErrFileActionForbidden)
	inner.AssertNotCalled(t, "GetFilePreview", mock.Anything)
}

func TestWithFilePolicyAllowsAdminReads(t *testing.T) {
	sessionID := model.NewId()
	fileID := model.NewId()
	info := &model.FileInfo{Id: fileID, Name: "notes.txt"}

	inner := mocks.NewMockClient(t)
	inner.On(
		"HasPermissionToFileAction",
		sessionID,
		fileID,
		model.AccessControlPolicyActionDownloadFileAttachment,
	).Return(true)
	inner.On("GetFileInfo", fileID).Return(info, nil)
	inner.On("GetFile", fileID).Return(io.NopCloser(strings.NewReader("hello")), nil)
	inner.On("GetFilePreview", fileID).Return(io.NopCloser(strings.NewReader("preview")), nil)

	mm := mmapi.WithFilePolicy(inner, sessionID)

	got, err := mm.GetFileInfo(fileID)
	require.NoError(t, err)
	assert.Equal(t, info, got)

	reader, err := mm.GetFile(fileID)
	require.NoError(t, err)
	body, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(body))

	previewReader, err := mm.GetFilePreview(fileID)
	require.NoError(t, err)
	previewBody, err := io.ReadAll(previewReader)
	require.NoError(t, err)
	assert.Equal(t, "preview", string(previewBody))
}

func TestWithFilePolicyFailsClosedWithoutSession(t *testing.T) {
	fileID := model.NewId()
	inner := mocks.NewMockClient(t)
	inner.On(
		"HasPermissionToFileAction",
		"",
		fileID,
		model.AccessControlPolicyActionDownloadFileAttachment,
	).Return(true).Maybe()

	mm := mmapi.WithFilePolicy(inner, "")

	_, err := mm.GetFileInfo(fileID)
	require.ErrorIs(t, err, mmapi.ErrFileActionForbidden)

	_, err = mm.GetFilePreview(fileID)
	require.ErrorIs(t, err, mmapi.ErrFileActionForbidden)
	inner.AssertNotCalled(t, "GetFilePreview", mock.Anything)
}

func TestWithFilePolicyGetFilePreviewNeverReadsPathWhenDenied(t *testing.T) {
	fileID := model.NewId()
	mockAPI := &plugintest.API{}
	permAPI := &stubFileActionPermAPI{allow: false}

	base := mmapi.NewClient(pluginapi.NewClient(mockAPI, nil), permAPI)
	mm := mmapi.WithFilePolicy(base, model.NewId())

	reader, err := mm.GetFilePreview(fileID)
	require.ErrorIs(t, err, mmapi.ErrFileActionForbidden)
	assert.Nil(t, reader)
	assert.Equal(t, 1, permAPI.calls)
	mockAPI.AssertNotCalled(t, "GetFileInfo", mock.Anything)
	mockAPI.AssertNotCalled(t, "ReadFile", mock.Anything)
}
