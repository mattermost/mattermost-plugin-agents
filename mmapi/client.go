// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mmapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// ErrKVNotFound disambiguates a missing key from a present-but-zero value:
// upstream pluginapi.KV.Get returns (nil err, empty bytes) for missing keys.
var ErrKVNotFound = errors.New("kv key not found")

// ErrFileActionForbidden is returned before an admin-level file read when the
// requesting session is absent or denied by the server's file policy.
var ErrFileActionForbidden = errors.New("file action is not permitted")

// ErrFilePreviewNotFound is returned by GetFilePreview when a file has no
// preview image (empty PreviewPath or missing preview blob in storage).
var ErrFilePreviewNotFound = errors.New("file preview not found")

// FileActionPermissionAPI is the narrow raw plugin API surface needed to
// enforce session-scoped file download policy.
type FileActionPermissionAPI interface {
	HasPermissionToFileAction(sessionID, fileID, action string) bool
}

type Client interface {
	GetUser(userID string) (*model.User, error)
	GetPost(postID string) (*model.Post, error)
	AddReaction(*model.Reaction) error
	GetPostThread(postID string) (*model.PostList, error)
	GetPostsSince(channelID string, since int64) (*model.PostList, error)
	GetPostsBefore(channelID, postID string, page, perPage int) (*model.PostList, error)
	CreatePost(post *model.Post) error
	UpdatePost(post *model.Post) error
	DM(senderID, receiverID string, post *model.Post) error
	GetTeam(teamID string) (*model.Team, error)
	GetChannel(channelID string) (*model.Channel, error)
	GetDirectChannel(userID1, userID2 string) (*model.Channel, error)
	PublishWebSocketEvent(event string, payload map[string]any, broadcast *model.WebsocketBroadcast)
	GetConfig() *model.Config
	RolesGrantPermission(roleNames []string, permissionID string) bool
	LogError(msg string, keyValuePairs ...any)
	LogWarn(msg string, keyValuePairs ...any)
	KVGet(key string, value any) error
	KVSet(key string, value any) error
	KVSetWithExpiry(key string, value any, ttl time.Duration) error
	KVCompareAndSet(key string, oldValue, newValue any) (bool, error)
	KVCompareAndSetWithExpiry(key string, oldValue, newValue any, ttl time.Duration) (bool, error)
	KVDelete(key string) error
	GetUserByUsername(username string) (*model.User, error)
	GetUserStatus(userID string) (*model.Status, error)
	HasPermissionTo(userID string, permission *model.Permission) bool
	GetPluginStatus(pluginID string) (*model.PluginStatus, error)
	PluginHTTP(req *http.Request) *http.Response
	LogDebug(msg string, keyValuePairs ...any)
	GetChannelByName(teamID, name string, includeDeleted bool) (*model.Channel, error)
	HasPermissionToTeam(userID, teamID string, permission *model.Permission) bool
	HasPermissionToChannel(userID, channelID string, permission *model.Permission) bool
	HasPermissionToFileAction(sessionID, fileID, action string) bool
	GetFileInfo(fileID string) (*model.FileInfo, error)
	GetFile(fileID string) (io.ReadCloser, error)
	GetFilePreview(fileID string) (io.ReadCloser, error)
	UploadFile(content io.Reader, fileName, channelID string) (*model.FileInfo, error)
	SendEphemeralPost(userID string, post *model.Post)
}

func NewClient(pluginAPI *pluginapi.Client, fileActionAPI ...FileActionPermissionAPI) Client {
	var policyAPI FileActionPermissionAPI
	if len(fileActionAPI) > 0 {
		policyAPI = fileActionAPI[0]
	}
	return &client{
		PostService:          pluginAPI.Post,
		UserService:          pluginAPI.User,
		FrontendService:      pluginAPI.Frontend,
		ConfigurationService: pluginAPI.Configuration,
		pluginAPI:            pluginAPI,
		fileActionAPI:        policyAPI,
	}
}

type client struct {
	pluginapi.PostService
	pluginapi.UserService
	pluginapi.FrontendService
	pluginapi.ConfigurationService
	pluginAPI     *pluginapi.Client
	fileActionAPI FileActionPermissionAPI
}

func (m *client) GetUser(userID string) (*model.User, error) {
	return m.pluginAPI.User.Get(userID)
}

func (m *client) GetTeam(teamID string) (*model.Team, error) {
	return m.pluginAPI.Team.Get(teamID)
}

func (m *client) GetChannel(channelID string) (*model.Channel, error) {
	return m.pluginAPI.Channel.Get(channelID)
}

func (m *client) GetDirectChannel(userID1, userID2 string) (*model.Channel, error) {
	return m.pluginAPI.Channel.GetDirect(userID1, userID2)
}

func (m *client) LogError(msg string, keyValuePairs ...any) {
	m.pluginAPI.Log.Error(msg, keyValuePairs...)
}

func (m *client) LogWarn(msg string, keyValuePairs ...any) {
	m.pluginAPI.Log.Warn(msg, keyValuePairs...)
}

// KVGet reads raw bytes from pluginapi so it can translate the upstream
// "(nil err, empty bytes)" reply for a missing key into ErrKVNotFound.
func (m *client) KVGet(key string, value any) error {
	var raw []byte
	if err := m.pluginAPI.KV.Get(key, &raw); err != nil {
		return err
	}
	if len(raw) == 0 {
		return ErrKVNotFound
	}
	if bytesOut, ok := value.(*[]byte); ok {
		*bytesOut = raw
		return nil
	}
	if err := json.Unmarshal(raw, value); err != nil {
		return fmt.Errorf("failed to unmarshal value for key %s: %w", key, err)
	}
	return nil
}

func IsKVNotFound(err error) bool {
	return errors.Is(err, ErrKVNotFound)
}

func (m *client) KVSet(key string, value any) error {
	_, err := m.pluginAPI.KV.Set(key, value)
	return err
}

func (m *client) KVSetWithExpiry(key string, value any, ttl time.Duration) error {
	_, err := m.pluginAPI.KV.Set(key, value, pluginapi.SetExpiry(ttl))
	return err
}

// KVCompareAndSet performs an atomic compare-and-set. If oldValue is nil, the
// write only succeeds when the key does not currently exist. Returns true when
// the write was applied, false when the current value differed from oldValue.
func (m *client) KVCompareAndSet(key string, oldValue, newValue any) (bool, error) {
	return m.pluginAPI.KV.Set(key, newValue, pluginapi.SetAtomic(oldValue))
}

// KVCompareAndSetWithExpiry performs an atomic compare-and-set with a TTL on
// the written value. It is used to acquire self-expiring leases: pass a nil
// oldValue so the write only succeeds when the key is absent (or its previous
// lease has expired).
func (m *client) KVCompareAndSetWithExpiry(key string, oldValue, newValue any, ttl time.Duration) (bool, error) {
	return m.pluginAPI.KV.Set(key, newValue, pluginapi.SetAtomic(oldValue), pluginapi.SetExpiry(ttl))
}

func (m *client) KVDelete(key string) error {
	return m.pluginAPI.KV.Delete(key)
}

func (m *client) GetUserByUsername(username string) (*model.User, error) {
	return m.pluginAPI.User.GetByUsername(username)
}

func (m *client) GetUserStatus(userID string) (*model.Status, error) {
	return m.pluginAPI.User.GetStatus(userID)
}

func (m *client) RolesGrantPermission(roleNames []string, permissionID string) bool {
	return m.pluginAPI.User.RolesGrantPermission(roleNames, permissionID)
}

func (m *client) GetPluginStatus(pluginID string) (*model.PluginStatus, error) {
	return m.pluginAPI.Plugin.GetPluginStatus(pluginID)
}

func (m *client) PluginHTTP(req *http.Request) *http.Response {
	return m.pluginAPI.Plugin.HTTP(req)
}

func (m *client) LogDebug(msg string, keyValuePairs ...any) {
	m.pluginAPI.Log.Debug(msg, keyValuePairs...)
}

func (m *client) GetChannelByName(teamID, name string, includeDeleted bool) (*model.Channel, error) {
	return m.pluginAPI.Channel.GetByName(teamID, name, includeDeleted)
}

func (m *client) GetFileInfo(fileID string) (*model.FileInfo, error) {
	return m.pluginAPI.File.GetInfo(fileID)
}

func (m *client) HasPermissionToFileAction(sessionID, fileID, action string) bool {
	return m.fileActionAPI != nil && m.fileActionAPI.HasPermissionToFileAction(sessionID, fileID, action)
}

func (m *client) GetFile(fileID string) (io.ReadCloser, error) {
	file, err := m.pluginAPI.File.Get(fileID)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(file), nil
}

func (m *client) GetFilePreview(fileID string) (io.ReadCloser, error) {
	info, err := m.pluginAPI.File.GetInfo(fileID)
	if err != nil {
		return nil, err
	}
	if info == nil || info.PreviewPath == "" {
		return nil, ErrFilePreviewNotFound
	}
	file, err := m.pluginAPI.File.GetByPath(info.PreviewPath)
	if err != nil {
		if IsNotFound(err) {
			return nil, ErrFilePreviewNotFound
		}
		return nil, err
	}
	return io.NopCloser(file), nil
}

// checkFileDownloadPermission gates admin-level file metadata and content
// reads using the requesting session. It intentionally does not accept a user
// ID: channel RBAC remains a separate, additive check at each call site.
func checkFileDownloadPermission(mm Client, sessionID, fileID string) error {
	allowed := mm.HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment)
	if sessionID == "" || !allowed {
		return ErrFileActionForbidden
	}
	return nil
}

func (m *client) UploadFile(content io.Reader, fileName, channelID string) (*model.FileInfo, error) {
	return m.pluginAPI.File.Upload(content, fileName, channelID)
}

func (m *client) SendEphemeralPost(userID string, post *model.Post) {
	m.PostService.SendEphemeralPost(userID, post)
}

// IsNotFound reports whether err says the requested Mattermost object does
// not exist, as opposed to failing to look it up.
func IsNotFound(err error) bool {
	if errors.Is(err, pluginapi.ErrNotFound) {
		return true
	}
	appErr, ok := errors.AsType[*model.AppError](err)
	return ok && appErr.StatusCode == http.StatusNotFound
}
