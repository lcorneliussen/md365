package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lcorneliussen/md365/internal/apierr"
)

const (
	// Files up to 4 MiB are sent in a single PUT; larger files use an upload session.
	simpleUploadMaxBytes = 4 * 1024 * 1024
	// Upload session chunks must be a multiple of 320 KiB.
	uploadChunkSize = 320 * 1024 * 16 // 5 MiB
	uploadTimeout   = 2 * time.Minute
	uploadRetries   = 3
)

var uploadRetryDelay = time.Second

// ConflictBehavior controls name collisions during DriveItem upload.
type ConflictBehavior string

const (
	ConflictFail    ConflictBehavior = "fail"
	ConflictReplace ConflictBehavior = "replace"
	ConflictRename  ConflictBehavior = "rename"
)

// UploadMethodForSize reports whether Graph will use a simple PUT or an upload session.
func UploadMethodForSize(size int64) string {
	if size <= simpleUploadMaxBytes {
		return "simple"
	}
	return "resumable"
}

// NormalizeConflictBehavior validates and returns a Graph conflict behavior.
func NormalizeConflictBehavior(value string) (ConflictBehavior, error) {
	switch behavior := ConflictBehavior(strings.ToLower(strings.TrimSpace(value))); behavior {
	case "", ConflictFail:
		return ConflictFail, nil
	case ConflictReplace, ConflictRename:
		return behavior, nil
	default:
		return "", fmt.Errorf("invalid conflict behavior %q (want fail, replace, or rename)", value)
	}
}

// ValidateUploadFileName rejects names that cannot address a single DriveItem.
func ValidateUploadFileName(name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("file name is required")
	}
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("file name must not contain path separators")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("invalid file name %q", name)
	}
	return nil
}

// NormalizeUploadFolderPath trims surrounding slashes and rejects ambiguous segments.
func NormalizeUploadFolderPath(folderPath string) (string, error) {
	folderPath = strings.Trim(folderPath, "/")
	if folderPath == "" {
		return "", nil
	}
	for _, segment := range strings.Split(folderPath, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", fmt.Errorf("invalid folder path %q", folderPath)
		}
	}
	return folderPath, nil
}

type uploadSession struct {
	UploadURL          string   `json:"uploadUrl"`
	ExpirationDateTime string   `json:"expirationDateTime,omitempty"`
	NextExpectedRanges []string `json:"nextExpectedRanges,omitempty"`
}

type createUploadSessionRequest struct {
	Item uploadSessionItem `json:"item"`
}

type uploadSessionItem struct {
	ConflictBehavior ConflictBehavior `json:"@microsoft.graph.conflictBehavior"`
	Name             string           `json:"name,omitempty"`
}

// UploadMyDriveFile uploads content into the signed-in user's OneDrive.
func (c *Client) UploadMyDriveFile(folderItemID, folderPath, fileName string, content io.Reader, size int64, conflict ConflictBehavior) (*DriveItem, error) {
	return c.uploadDriveFile("me/drive", folderItemID, folderPath, fileName, content, size, conflict)
}

// UploadGroupDriveFile uploads content into a Microsoft 365 group's default library.
func (c *Client) UploadGroupDriveFile(groupID, folderItemID, folderPath, fileName string, content io.Reader, size int64, conflict ConflictBehavior) (*DriveItem, error) {
	if groupID == "" {
		return nil, fmt.Errorf("group ID is required")
	}
	return c.uploadDriveFile("groups/"+url.PathEscape(groupID)+"/drive", folderItemID, folderPath, fileName, content, size, conflict)
}

// UploadSiteDriveFile uploads content into a SharePoint site's default document library.
func (c *Client) UploadSiteDriveFile(siteID, folderItemID, folderPath, fileName string, content io.Reader, size int64, conflict ConflictBehavior) (*DriveItem, error) {
	if siteID == "" {
		return nil, fmt.Errorf("site ID is required")
	}
	return c.uploadDriveFile("sites/"+url.PathEscape(siteID)+"/drive", folderItemID, folderPath, fileName, content, size, conflict)
}

// UploadDriveFile uploads content into a known OneDrive or SharePoint document library.
func (c *Client) UploadDriveFile(driveID, folderItemID, folderPath, fileName string, content io.Reader, size int64, conflict ConflictBehavior) (*DriveItem, error) {
	if driveID == "" {
		return nil, fmt.Errorf("drive ID is required")
	}
	return c.uploadDriveFile("drives/"+url.PathEscape(driveID), folderItemID, folderPath, fileName, content, size, conflict)
}

func (c *Client) uploadDriveFile(prefix, folderItemID, folderPath, fileName string, content io.Reader, size int64, conflict ConflictBehavior) (*DriveItem, error) {
	if err := ValidateUploadFileName(fileName); err != nil {
		return nil, err
	}
	folderPath, err := NormalizeUploadFolderPath(folderPath)
	if err != nil {
		return nil, err
	}
	if content == nil {
		return nil, fmt.Errorf("file content is required")
	}
	if size < 0 {
		return nil, fmt.Errorf("file size must not be negative")
	}
	conflict, err = NormalizeConflictBehavior(string(conflict))
	if err != nil {
		return nil, err
	}
	if folderItemID != "" && folderPath != "" {
		return nil, fmt.Errorf("folder item ID and folder path are mutually exclusive")
	}

	if size <= simpleUploadMaxBytes {
		return c.simpleUpload(driveItemActionURL(prefix, folderItemID, folderPath, fileName, "content"), content, size, conflict)
	}
	sessionURL := driveItemActionURL(prefix, folderItemID, folderPath, fileName, "createUploadSession")
	verifier := &uploadVerifier{client: c, itemURL: driveItemURL(prefix, folderItemID, folderPath, fileName), conflict: conflict, size: size}
	return c.resumableUpload(sessionURL, fileName, content, size, conflict, verifier)
}

func readExactly(content io.Reader, size int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(content, size+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read local file: %w", err)
	}
	if int64(len(data)) != size {
		return nil, fmt.Errorf("local file size changed during upload (expected %d bytes, read %d)", size, len(data))
	}
	return data, nil
}

func (c *Client) simpleUpload(reqURL string, content io.Reader, size int64, conflict ConflictBehavior) (*DriveItem, error) {
	data, err := readExactly(content, size)
	if err != nil {
		return nil, err
	}
	reqURL += "?@microsoft.graph.conflictBehavior=" + url.QueryEscape(string(conflict))
	resp, err := c.doUpload(c.ctx, http.MethodPut, reqURL, data, map[string]string{
		"Authorization": "Bearer " + c.Token,
		"Content-Type":  "application/octet-stream",
	})
	if err != nil {
		return nil, err
	}
	if resp.status >= 400 {
		return nil, resp.err()
	}
	return parseDriveItemResponse(resp.body, "upload")
}

func (c *Client) resumableUpload(sessionURL, fileName string, content io.Reader, size int64, conflict ConflictBehavior, verifier *uploadVerifier) (*DriveItem, error) {
	payload, err := json.Marshal(createUploadSessionRequest{Item: uploadSessionItem{
		ConflictBehavior: conflict,
		Name:             fileName,
	}})
	if err != nil {
		return nil, fmt.Errorf("failed to encode upload session request: %w", err)
	}
	sessionBody, err := c.doRequest(http.MethodPost, sessionURL, payload)
	if err != nil {
		return nil, err
	}
	var session uploadSession
	if err := json.Unmarshal(sessionBody, &session); err != nil {
		return nil, fmt.Errorf("failed to parse upload session: %w", err)
	}
	if err := validateUploadURL(session.UploadURL); err != nil {
		return nil, err
	}

	item, err := c.sendUploadChunks(session.UploadURL, content, size, verifier)
	if err != nil {
		c.cancelUploadSession(session.UploadURL)
		return nil, err
	}
	return item, nil
}

func validateUploadURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("upload session did not include an upload URL")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("upload session returned an invalid upload URL")
	}
	root, _ := url.Parse(apiRoot())
	if parsed.Scheme != "https" && (root == nil || parsed.Scheme != root.Scheme) {
		return fmt.Errorf("upload session returned an insecure upload URL")
	}
	return nil
}

func (c *Client) sendUploadChunks(uploadURL string, content io.Reader, size int64, verifier *uploadVerifier) (*DriveItem, error) {
	readerAt, ok := content.(io.ReaderAt)
	if !ok {
		data, err := readExactly(content, size)
		if err != nil {
			return nil, err
		}
		readerAt = bytes.NewReader(data)
	}

	chunk := make([]byte, min(size, uploadChunkSize))
	failures := 0
	var ambiguous error
	for offset := int64(0); offset < size; {
		end := min(offset+uploadChunkSize, size)
		part := chunk[:end-offset]
		n, err := readerAt.ReadAt(part, offset)
		if n != len(part) {
			if err != nil && err != io.EOF {
				return nil, fmt.Errorf("failed to read upload chunk at offset %d: %w", offset, err)
			}
			return nil, fmt.Errorf("local file size changed during upload (short read at offset %d)", offset)
		}

		if end == size {
			verifier.prepare()
		}
		settle := func() (*DriveItem, error) {
			// Close any lingering session so it cannot commit after verification.
			c.cancelUploadSession(uploadURL)
			return verifier.confirm(readerAt, ambiguous)
		}

		// The upload URL is pre-authenticated; sending Authorization makes it fail.
		resp, err := c.doUpload(c.ctx, http.MethodPut, uploadURL, part, map[string]string{
			"Content-Range": fmt.Sprintf("bytes %d-%d/%d", offset, end-1, size),
			"Content-Type":  "application/octet-stream",
		})
		if err == nil && resp.status >= 400 {
			err = resp.err()
		}
		if err != nil {
			if c.ctx.Err() != nil {
				return nil, err
			}
			if code := apierr.As(err).Code; end == size && (code == apierr.CodeNetwork || code == apierr.CodeRetryable) {
				ambiguous = err
			}
			if ambiguous != nil && (resp.status == http.StatusNotFound || (failures >= uploadRetries && retryableChunk(err))) {
				return settle()
			}
			if failures >= uploadRetries || !retryableChunk(err) {
				return nil, err
			}
			failures++
			if waitErr := waitForRetry(c.ctx, resp.retryAfter, failures); waitErr != nil {
				return nil, waitErr
			}
			next, statusErr := c.uploadSessionOffset(uploadURL, size)
			if statusErr != nil {
				if ambiguous != nil && !retryableChunk(statusErr) && c.ctx.Err() == nil {
					return settle()
				}
				if resp.status == http.StatusRequestedRangeNotSatisfiable || !retryableChunk(statusErr) {
					return nil, statusErr
				}
				continue
			}
			ambiguous = nil
			offset = next
			continue
		}

		ambiguous = nil
		switch resp.status {
		case http.StatusOK, http.StatusCreated:
			return parseDriveItemResponse(resp.body, "upload")
		case http.StatusAccepted:
			next, ok := nextUploadOffset(resp.body, size)
			if !ok {
				next = end
			}
			if next <= offset {
				return nil, fmt.Errorf("upload session made no progress at offset %d", offset)
			}
			offset = next
			failures = 0
		default:
			return nil, apierr.Graph(resp.status, fmt.Sprintf("unexpected upload session status HTTP %d", resp.status))
		}
	}
	return nil, fmt.Errorf("upload session ended without returning the uploaded file")
}

func retryableChunk(err error) bool {
	e := apierr.As(err)
	switch e.Code {
	case apierr.CodeNetwork, apierr.CodeRetryable, apierr.CodeRateLimit:
		return true
	}
	return e.HTTPStatus == http.StatusRequestedRangeNotSatisfiable
}

func waitForRetry(ctx context.Context, retryAfter time.Duration, attempt int) error {
	delay := uploadRetryDelay * time.Duration(1<<(attempt-1))
	if retryAfter > 0 {
		delay = min(retryAfter, time.Minute)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) uploadSessionOffset(uploadURL string, size int64) (int64, error) {
	resp, err := c.doUpload(c.ctx, http.MethodGet, uploadURL, nil, nil)
	if err != nil {
		return 0, err
	}
	if resp.status >= 400 {
		return 0, resp.err()
	}
	next, ok := nextUploadOffset(resp.body, size)
	if !ok {
		return 0, fmt.Errorf("upload session status did not include the next expected range")
	}
	return next, nil
}

func nextUploadOffset(body []byte, size int64) (int64, bool) {
	var session uploadSession
	if err := json.Unmarshal(body, &session); err != nil || len(session.NextExpectedRanges) == 0 {
		return 0, false
	}
	start, _, found := strings.Cut(session.NextExpectedRanges[0], "-")
	if !found {
		return 0, false
	}
	offset, err := strconv.ParseInt(strings.TrimSpace(start), 10, 64)
	if err != nil || offset < 0 || offset >= size {
		return 0, false
	}
	return offset, true
}

func (c *Client) cancelUploadSession(uploadURL string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), 10*time.Second)
	defer cancel()
	_, _ = c.doUpload(ctx, http.MethodDelete, uploadURL, nil, nil)
}

func driveItemActionURL(prefix, folderItemID, folderPath, fileName, action string) string {
	root := apiRoot()
	switch {
	case folderItemID != "":
		return fmt.Sprintf("%s/%s/items/%s:/%s:/%s", root, prefix, url.PathEscape(folderItemID), url.PathEscape(fileName), action)
	case strings.Trim(folderPath, "/") != "":
		itemPath := strings.Trim(folderPath, "/") + "/" + fileName
		return fmt.Sprintf("%s/%s/root:/%s:/%s", root, prefix, escapeDrivePath(itemPath), action)
	default:
		return fmt.Sprintf("%s/%s/root:/%s:/%s", root, prefix, url.PathEscape(fileName), action)
	}
}

func parseDriveItemResponse(data []byte, action string) (*DriveItem, error) {
	var item DriveItem
	if err := json.Unmarshal(data, &item); err != nil {
		return nil, fmt.Errorf("failed to parse %s response: %w", action, err)
	}
	if item.ID == "" {
		return nil, fmt.Errorf("%s response did not include a DriveItem id", action)
	}
	return &item, nil
}

type uploadResponse struct {
	status     int
	body       []byte
	retryAfter time.Duration
}

func (r uploadResponse) err() error {
	var errResp ErrorResponse
	if json.Unmarshal(r.body, &errResp) == nil && errResp.Error.Message != "" {
		return apierr.Graph(r.status, errResp.Error.Message)
	}
	return apierr.Graph(r.status, fmt.Sprintf("Microsoft Graph error (HTTP %d)", r.status))
}

func (c *Client) doUpload(ctx context.Context, method, reqURL string, body []byte, headers map[string]string) (uploadResponse, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, reader)
	if err != nil {
		return uploadResponse{}, fmt.Errorf("failed to create upload request: %w", redactURL(err))
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	client := &http.Client{Timeout: uploadTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return uploadResponse{}, apierr.Network("Microsoft Graph upload request failed", redactURL(err))
	}
	defer resp.Body.Close()

	result := uploadResponse{status: resp.StatusCode}
	if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
		result.retryAfter = time.Duration(seconds) * time.Second
	}
	result.body, err = io.ReadAll(resp.Body)
	if err != nil {
		if resp.StatusCode >= 400 {
			return result, apierr.WrapGraph(resp.StatusCode, "failed to read Microsoft Graph upload error response", err)
		}
		return uploadResponse{}, apierr.Network("failed to read Microsoft Graph upload response", err)
	}
	return result, nil
}

// redactURL drops the request URL, which for upload sessions carries a credential.
func redactURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}
