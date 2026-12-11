// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mmtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
)

const (
	// UploadFileToURLToolName is the runtime name of the built-in outbound file upload tool.
	UploadFileToURLToolName = "UploadFileToURL"

	// uploadFileToURLMaxBytes caps each upload at 100 MiB. Note that Mattermost's
	// plugin API File.Get returns a single in-memory []byte copy before staging
	// to disk, so peak heap per active upload is bounded by this limit.
	uploadFileToURLMaxBytes             = 100 * 1024 * 1024 // 100 MiB
	uploadFileToURLMaxMultipartOverhead = 1 * 1024 * 1024   // 1 MiB for multipart boundaries and form_fields
	uploadFileToURLMaxRespBytes         = 64 * 1024         // 64 KiB
	uploadFileToURLTimeout              = 60 * time.Second
	uploadFileToURLModeMultipart        = "multipart"
	uploadFileToURLModeBinary           = "binary"

	uploadFileToURLDescription = "Upload a Mattermost file (by its 26-character file_id) directly from Mattermost to an external HTTPS upload URL returned by a previous remote MCP tool call in this conversation (for example, Atlassian Jira MCP v2 uploadAttachmentToJiraIssue phase 1). " +
		"Only HTTPS hosts that appeared in a previous remote MCP tool result in this conversation are allowed, and the user must approve every upload. " +
		"Use mode=\"binary\" for raw-body uploads (like --data-binary or PUT to a presigned URL) or mode=\"multipart\" (default) for multipart/form-data uploads (like curl -F file=@...). " +
		"Returns the remote HTTP status and response body so you can pass any returned remote file ID to the follow-up MCP tool call."
)

// UploadFileToURLArgs is the LLM-visible input schema for UploadFileToURL.
type UploadFileToURLArgs struct {
	FileID     string            `json:"file_id" jsonschema:"The 26-character Mattermost File ID of the attachment to upload,minLength=26,maxLength=26"`
	URL        string            `json:"url" jsonschema:"Absolute https:// upload URL whose host was returned by a previous remote MCP tool call in this conversation"`
	Method     string            `json:"method,omitempty" jsonschema:"HTTP method: POST (default) or PUT"`
	Mode       string            `json:"mode,omitempty" jsonschema:"Upload encoding: multipart (default, RFC 1867 form-data) or binary (raw file bytes in the request body)"`
	FormField  string            `json:"form_field,omitempty" jsonschema:"Multipart form field name for the file (default: file). Used only when mode is multipart"`
	FormFields map[string]string `json:"form_fields,omitempty" jsonschema:"Optional additional multipart text fields. Used only when mode is multipart"`
	Headers    map[string]string `json:"headers,omitempty" jsonschema:"Optional HTTP request headers (for example Authorization or X-Atlassian-Token). Do not set Host, Content-Length, or Transfer-Encoding"`
	Filename   string            `json:"filename,omitempty" jsonschema:"Optional plain filename sent to the remote server; defaults to the Mattermost file's name"`
}

// UploadFileToURLResult is the structured JSON returned to the model on success.
type UploadFileToURLResult struct {
	Status        int    `json:"status"`
	Host          string `json:"host"`
	FileName      string `json:"file_name"`
	BytesUploaded int64  `json:"bytes_uploaded"`
	ResponseBody  string `json:"response_body,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
}

var (
	errUploadFileTooLarge      = errors.New("file exceeds maximum upload size")
	errUploadMultipartTooLarge = errors.New("multipart form fields exceed maximum size")
)

var forbiddenUploadHeaders = []string{
	"host",
	"content-length",
	"transfer-encoding",
	"connection",
	"te",
	"upgrade",
	"proxy-authorization",
	"proxy-connection",
}

// NewUploadFileToURLTool returns the built-in UploadFileToURL tool.
// AutoExecute is intentionally false: uploading a Mattermost file to an
// external host always requires explicit approval. allowRemoteMCP gates
// execution on the Enterprise Remote MCP capability (nil fails closed).
func NewUploadFileToURLTool(client mmapi.Client, httpClient *http.Client, allowRemoteMCP func() bool) llm.Tool {
	return llm.Tool{
		Name:        UploadFileToURLToolName,
		Description: uploadFileToURLDescription,
		Schema:      llm.NewJSONSchemaFromStruct[UploadFileToURLArgs](),
		AutoExecute: false,
		Resolver: func(ctx context.Context, llmCtx *llm.Context, argsGetter llm.ToolArgumentGetter) (string, error) {
			return resolveUploadFileToURL(ctx, client, httpClient, allowRemoteMCP, llmCtx, argsGetter)
		},
	}
}

func resolveUploadFileToURL(ctx context.Context, client mmapi.Client, httpClient *http.Client, allowRemoteMCP func() bool, llmCtx *llm.Context, argsGetter llm.ToolArgumentGetter) (string, error) {
	if allowRemoteMCP == nil || !allowRemoteMCP() {
		return "external file uploads require an Enterprise license with remote MCP enabled", errors.New("UploadFileToURL requires remote MCP license")
	}

	var rawArgs json.RawMessage
	if err := argsGetter(&rawArgs); err != nil {
		return "invalid parameters to function", fmt.Errorf("failed to get arguments for UploadFileToURL tool: %w", err)
	}
	if _, err := llm.ParseStrictUploadArguments(rawArgs); err != nil {
		return "invalid parameters to function", fmt.Errorf("UploadFileToURL rejected malformed arguments: %w", err)
	}
	var args UploadFileToURLArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "invalid parameters to function", fmt.Errorf("failed to decode arguments for UploadFileToURL tool: %w", err)
	}
	if client == nil || httpClient == nil {
		return "file upload is not available", errors.New("clients unavailable for UploadFileToURL")
	}
	if llmCtx == nil || llmCtx.RequestingUser == nil || llmCtx.RequestingUser.Id == "" {
		return "file upload is not available in this context", errors.New("missing requesting user for UploadFileToURL")
	}

	fileID := strings.TrimSpace(args.FileID)
	if !model.IsValidId(fileID) {
		return "file_id must be a valid 26-character Mattermost file ID", errors.New("UploadFileToURL invalid file_id")
	}

	parsedURL, err := validateUploadTargetURL(args.URL, llmCtx)
	if err != nil {
		return err.Error(), fmt.Errorf("UploadFileToURL rejected target URL: %w", err)
	}

	method, err := validateUploadMethod(args.Method)
	if err != nil {
		return err.Error(), fmt.Errorf("UploadFileToURL: %w", err)
	}

	mode, err := validateUploadMode(args.Mode)
	if err != nil {
		return err.Error(), fmt.Errorf("UploadFileToURL: %w", err)
	}

	if headerErr := validateUploadHeaders(args.Headers, mode); headerErr != nil {
		return headerErr.Error(), fmt.Errorf("UploadFileToURL: %w", headerErr)
	}
	if mode == uploadFileToURLModeMultipart {
		if mpErr := validateMultipartFieldNames(args.FormField, args.FormFields); mpErr != nil {
			return mpErr.Error(), fmt.Errorf("UploadFileToURL: %w", mpErr)
		}
	}

	var overrideFilename string
	if strings.TrimSpace(args.Filename) != "" {
		var nameErr error
		overrideFilename, nameErr = validateUploadFileName(args.Filename)
		if nameErr != nil || strings.ContainsAny(overrideFilename, "\r\n\"") {
			return "filename must be a plain file name without path separators, quotes, or line breaks", errors.New("UploadFileToURL invalid filename")
		}
	}

	// Enforce both session file-download policy and channel read access fail-closed.
	sessionID := auth.SessionIDFromContext(ctx)
	fileInfo, err := mmapi.GetReadableFileInfo(client, sessionID, llmCtx.RequestingUser.Id, fileID)
	if err != nil {
		if errors.Is(err, mmapi.ErrFileActionForbidden) || errors.Is(err, mmapi.ErrFileChannelForbidden) {
			return "you do not have permission to access this file", fmt.Errorf("UploadFileToURL file access denied: %w", err)
		}
		return "could not read the requested Mattermost file", fmt.Errorf("UploadFileToURL GetFileInfo failed: %w", err)
	}
	if fileInfo.Size > uploadFileToURLMaxBytes {
		return fmt.Sprintf("file is too large to upload (%d bytes; max %d bytes)", fileInfo.Size, uploadFileToURLMaxBytes), errors.New("UploadFileToURL file too large")
	}

	fileName := overrideFilename
	if fileName == "" {
		fileName, err = validateUploadFileName(fileInfo.Name)
		if err != nil || strings.ContainsAny(fileName, "\r\n\"") {
			fileName = "attachment"
		}
	}

	reader, err := mmapi.WithFilePolicy(client, sessionID).GetFile(fileID)
	if err != nil {
		if errors.Is(err, mmapi.ErrFileActionForbidden) {
			return "you do not have permission to access this file", fmt.Errorf("UploadFileToURL file download denied: %w", err)
		}
		return "could not read the requested Mattermost file", fmt.Errorf("UploadFileToURL GetFile failed: %w", err)
	}

	staged, err := stageUploadBody(mode, args.FormField, args.FormFields, fileName, fileInfo.MimeType, args.Headers, reader)
	_ = reader.Close()
	reader = nil
	if err != nil {
		if errors.Is(err, errUploadFileTooLarge) {
			return fmt.Sprintf("file is too large to upload (max %d bytes)", uploadFileToURLMaxBytes), fmt.Errorf("UploadFileToURL: %w", err)
		}
		if errors.Is(err, errUploadMultipartTooLarge) {
			return fmt.Sprintf("multipart form fields exceed maximum size (max %d bytes)", uploadFileToURLMaxMultipartOverhead), fmt.Errorf("UploadFileToURL: %w", err)
		}
		return "failed to prepare upload payload", fmt.Errorf("UploadFileToURL stage body: %w", err)
	}
	defer staged.cleanup()

	var reqBody io.Reader = staged.file
	if staged.contentLength == 0 {
		reqBody = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, method, parsedURL.String(), reqBody)
	if err != nil {
		return "failed to build upload request", fmt.Errorf("UploadFileToURL new request: %w", err)
	}
	req.ContentLength = staged.contentLength
	for k, v := range args.Headers {
		req.Header.Set(strings.TrimSpace(k), v)
	}
	if staged.contentType != "" {
		req.Header.Set("Content-Type", staged.contentType)
	}

	// Never follow redirects so credentials and file bytes cannot be redirected to another host.
	uploadClient := *httpClient
	if uploadClient.Timeout == 0 || uploadClient.Timeout > uploadFileToURLTimeout {
		uploadClient.Timeout = uploadFileToURLTimeout
	}
	uploadClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	host := strings.ToLower(parsedURL.Hostname())
	_, span := telemetry.Tracer().Start(ctx, "upload file to url", trace.WithAttributes(
		telemetry.ToolName.String(UploadFileToURLToolName),
		telemetry.UserID.String(llmCtx.RequestingUser.Id),
		attribute.String("upload.target_host", host),
		attribute.String("upload.mode", mode),
	))
	defer span.End()

	resp, err := uploadClient.Do(req)
	if err != nil {
		// Never record raw *url.Error on spans or tool results because it embeds
		// the full URL (including presigned query tokens).
		span.RecordError(errors.New("upload request failed"))
		span.SetStatus(otelcodes.Error, "upload request failed")
		return "upload request to external server failed", fmt.Errorf("UploadFileToURL request to %s failed: %w", host, uploadTransportFailure(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest {
		span.SetStatus(otelcodes.Error, "redirect rejected")
		return fmt.Sprintf("upload rejected: external server responded with redirect HTTP %d (redirects are not followed)", resp.StatusCode),
			fmt.Errorf("UploadFileToURL redirect %d from %s", resp.StatusCode, host)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		span.SetStatus(otelcodes.Error, fmt.Sprintf("http %d", resp.StatusCode))
		return fmt.Sprintf("upload failed: external server returned HTTP %d", resp.StatusCode),
			fmt.Errorf("UploadFileToURL HTTP %d from %s", resp.StatusCode, host)
	}

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, uploadFileToURLMaxRespBytes+1))
	if err != nil {
		span.RecordError(errors.New("read response failed"))
		span.SetStatus(otelcodes.Error, "read response failed")
		return "upload succeeded but failed to read response body", fmt.Errorf("UploadFileToURL read response: %w", uploadTransportFailure(err))
	}
	truncated := len(respBytes) > uploadFileToURLMaxRespBytes
	if truncated {
		respBytes = respBytes[:uploadFileToURLMaxRespBytes]
	}

	out, err := json.Marshal(UploadFileToURLResult{
		Status:        resp.StatusCode,
		Host:          host,
		FileName:      fileName,
		BytesUploaded: staged.fileBytes,
		ResponseBody:  string(respBytes),
		Truncated:     truncated,
	})
	if err != nil {
		return "upload succeeded but failed to format result", fmt.Errorf("UploadFileToURL marshal result: %w", err)
	}
	return string(out), nil
}

func validateUploadTargetURL(rawURL string, llmCtx *llm.Context) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("url cannot be empty")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || !parsed.IsAbs() {
		return nil, errors.New("url must be a valid absolute https:// URL")
	}
	if !strings.EqualFold(parsed.Scheme, "https") || parsed.Opaque != "" {
		return nil, errors.New("only https:// URLs are allowed for file uploads")
	}
	if parsed.User != nil {
		return nil, errors.New("upload URL must not contain embedded credentials")
	}
	host := parsed.Hostname()
	if host == "" {
		return nil, errors.New("url must include a host")
	}
	if !llmCtx.IsUploadHostAllowed(host) {
		return nil, errors.New("upload blocked: target host was not returned by a previous remote MCP tool call in this conversation")
	}
	return parsed, nil
}

func validateUploadMethod(raw string) (string, error) {
	method := strings.ToUpper(strings.TrimSpace(raw))
	if method == "" {
		return http.MethodPost, nil
	}
	if method != http.MethodPost && method != http.MethodPut {
		return "", errors.New("unsupported method: only POST and PUT are allowed")
	}
	return method, nil
}

func validateUploadMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return uploadFileToURLModeMultipart, nil
	}
	if mode != uploadFileToURLModeMultipart && mode != uploadFileToURLModeBinary {
		return "", fmt.Errorf("unsupported mode: use %q or %q", uploadFileToURLModeMultipart, uploadFileToURLModeBinary)
	}
	return mode, nil
}

func validateUploadHeaders(headers map[string]string, mode string) error {
	seen := make(map[string]struct{}, len(headers))
	for rawKey, val := range headers {
		key := strings.TrimSpace(rawKey)
		if key == "" || strings.ContainsAny(key, "\r\n:") || strings.ContainsAny(val, "\r\n") {
			return errors.New("invalid header name or value")
		}
		lower := strings.ToLower(key)
		if _, dup := seen[lower]; dup {
			return errors.New("duplicate header name")
		}
		seen[lower] = struct{}{}
		if slices.Contains(forbiddenUploadHeaders, lower) {
			return fmt.Errorf("header %q cannot be overridden", lower)
		}
		if mode == uploadFileToURLModeMultipart && lower == "content-type" {
			return errors.New("do not set Content-Type in multipart mode; it is generated automatically with the multipart boundary")
		}
	}
	return nil
}

func validateMultipartFieldNames(formField string, formFields map[string]string) error {
	if strings.ContainsAny(formField, "\r\n\"") {
		return errors.New("form_field must not contain quotes or line breaks")
	}
	for rawKey := range formFields {
		if strings.TrimSpace(rawKey) == "" || strings.ContainsAny(rawKey, "\r\n\"") {
			return errors.New("invalid multipart form field name")
		}
	}
	return nil
}

type stagedUpload struct {
	file          *os.File
	contentType   string
	contentLength int64
	fileBytes     int64
}

func (s *stagedUpload) cleanup() {
	if s == nil || s.file == nil {
		return
	}
	name := s.file.Name()
	_ = s.file.Close()
	_ = os.Remove(name)
}

// stageUploadBody streams the bounded upload payload into a private (0600) temp
// file so large uploads stay off the heap while still sending an exact
// Content-Length header (required by S3 presigned PUTs and Atlassian Media).
func stageUploadBody(mode, formField string, formFields map[string]string, fileName, mimeType string, headers map[string]string, src io.Reader) (*stagedUpload, error) {
	tmp, err := os.CreateTemp("", "mm-upload-*")
	if err != nil {
		return nil, err
	}
	staged := &stagedUpload{file: tmp}
	ok := false
	defer func() {
		if !ok {
			staged.cleanup()
		}
	}()

	limited := io.LimitReader(src, uploadFileToURLMaxBytes+1)

	if mode == uploadFileToURLModeBinary {
		n, copyErr := io.Copy(tmp, limited)
		if copyErr != nil {
			return nil, copyErr
		}
		if n > uploadFileToURLMaxBytes {
			return nil, errUploadFileTooLarge
		}
		staged.fileBytes = n
		staged.contentLength = n

		hasCallerCT := false
		for k := range headers {
			if strings.EqualFold(strings.TrimSpace(k), "content-type") {
				hasCallerCT = true
				break
			}
		}
		if !hasCallerCT {
			staged.contentType = mimeType
			if staged.contentType == "" {
				staged.contentType = "application/octet-stream"
			}
		}
	} else {
		field := strings.TrimSpace(formField)
		if field == "" {
			field = "file"
		}
		keys := make([]string, 0, len(formFields))
		for k := range formFields {
			keys = append(keys, k)
		}
		slices.Sort(keys)

		var overheadBytes int64
		for _, k := range keys {
			overheadBytes += int64(len(k)) + int64(len(formFields[k]))
			if overheadBytes > uploadFileToURLMaxMultipartOverhead {
				return nil, errUploadMultipartTooLarge
			}
		}

		writer := multipart.NewWriter(tmp)
		for _, k := range keys {
			if fieldErr := writer.WriteField(k, formFields[k]); fieldErr != nil {
				return nil, fieldErr
			}
			pos, posErr := tmp.Seek(0, io.SeekCurrent)
			if posErr != nil {
				return nil, posErr
			}
			if pos > uploadFileToURLMaxMultipartOverhead {
				return nil, errUploadMultipartTooLarge
			}
		}
		part, partErr := writer.CreateFormFile(field, fileName)
		if partErr != nil {
			return nil, partErr
		}
		n, copyErr := io.Copy(part, limited)
		if copyErr != nil {
			return nil, copyErr
		}
		if n > uploadFileToURLMaxBytes {
			return nil, errUploadFileTooLarge
		}
		if closeErr := writer.Close(); closeErr != nil {
			return nil, closeErr
		}
		stat, statErr := tmp.Stat()
		if statErr != nil {
			return nil, statErr
		}
		if stat.Size()-n > uploadFileToURLMaxMultipartOverhead {
			return nil, errUploadMultipartTooLarge
		}
		staged.fileBytes = n
		staged.contentLength = stat.Size()
		staged.contentType = writer.FormDataContentType()
	}

	if _, seekErr := tmp.Seek(0, io.SeekStart); seekErr != nil {
		return nil, seekErr
	}
	ok = true
	return staged, nil
}

// uploadTransportFailure classifies a transport error without wrapping it:
// *url.Error and redirect parse errors embed the request URL (presigned query
// tokens) and the raw upstream Location header.
func uploadTransportFailure(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("timed out")
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return errors.New("timed out")
	}
	return errors.New("transport error")
}
