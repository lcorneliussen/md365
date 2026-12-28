package graph

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/lcorneliussen/md365/internal/apierr"
)

const (
	// Graph recommends simple PUT uploads for files under 4 MiB.
	simpleUploadMaxBytes = 4 * 1024 * 1024
	// Upload session chunks must be a multiple of 320 KiB.
	uploadChunkSize = 320 * 1024 * 16 // 5 MiB
)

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
	switch ConflictBehavior(strings.ToLower(strings.TrimSpace(value))) {
	case "", ConflictFail:
		return ConflictFail, nil
	case ConflictReplace:
		return ConflictReplace, nil
	case ConflictRename:
		return ConflictRename, nil
	default:
		return "", fmt.Errorf("invalid conflict behavior %q (want fail, replace, or rename)", value)
	}
}

type uploadSession struct {
	UploadURL          string `json:"uploadUrl"`
	ExpirationDateTime string `json:"expirationDateTime,omitempty"`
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
	fileName = strings.TrimSpace(fileName)
	if fileName == "" {
		return nil, fmt.Errorf("file name is required")
	}
	if strings.Contains(fileName, "/") || strings.Contains(fileName, "\\") {
		return nil, fmt.Errorf("file name must not contain path separators")
	}
	if content == nil {
		return nil, fmt.Errorf("file content is required")
	}
	if size < 0 {
		return nil, fmt.Errorf("file size must not be negative")
	}
	if conflict == "" {
		conflict = ConflictFail
	}
	if _, err := NormalizeConflictBehavior(string(conflict)); err != nil {
		return nil, err
	}
	if folderItemID != "" && strings.Trim(folderPath, "/") != "" {
		return nil, fmt.Errorf("folder item ID and folder path are mutually exclusive")
	}

	if size <= simpleUploadMaxBytes {
		return c.simpleUpload(prefix, folderItemID, folderPath, fileName, content, size, conflict)
	}
	return c.resumableUpload(prefix, folderItemID, folderPath, fileName, content, size, conflict)
}

func (c *Client) simpleUpload(prefix, folderItemID, folderPath, fileName string, content io.Reader, size int64, conflict ConflictBehavior) (*DriveItem, error) {
	data, err := io.ReadAll(io.LimitReader(content, size+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read local file: %w", err)
	}
	if int64(len(data)) != size {
		return nil, fmt.Errorf("local file size changed during upload (expected %d bytes, read %d)", size, len(data))
	}

	reqURL := driveItemContentURL(prefix, folderItemID, folderPath, fileName)
	query := url.Values{}
	query.Set("@microsoft.graph.conflictBehavior", string(conflict))
	reqURL += "?" + query.Encode()

	resp, err := c.doUploadRequest(http.MethodPut, reqURL, bytes.NewReader(data), map[string]string{
		"Content-Type":   "application/octet-stream",
		"Content-Length": fmt.Sprintf("%d", size),
	}, true)
	if err != nil {
		return nil, err
	}
	return parseDriveItemResponse(resp, "upload")
}

func (c *Client) resumableUpload(prefix, folderItemID, folderPath, fileName string, content io.Reader, size int64, conflict ConflictBehavior) (*DriveItem, error) {
	sessionURL := driveItemCreateUploadSessionURL(prefix, folderItemID, folderPath, fileName)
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
	if strings.TrimSpace(session.UploadURL) == "" {
		return nil, fmt.Errorf("upload session did not include an upload URL")
	}

	readerAt, ok := content.(io.ReaderAt)
	if !ok {
		data, err := io.ReadAll(io.LimitReader(content, size+1))
		if err != nil {
			return nil, fmt.Errorf("failed to read local file: %w", err)
		}
		if int64(len(data)) != size {
			return nil, fmt.Errorf("local file size changed during upload (expected %d bytes, read %d)", size, len(data))
		}
		readerAt = bytes.NewReader(data)
	}

	var last []byte
	for offset := int64(0); offset < size; {
		end := offset + uploadChunkSize
		if end > size {
			end = size
		}
		chunk := make([]byte, end-offset)
		n, err := readerAt.ReadAt(chunk, offset)
		if n != len(chunk) {
			return nil, fmt.Errorf("failed to read upload chunk at offset %d: short read (%d of %d bytes)", offset, n, len(chunk))
		}
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("failed to read upload chunk at offset %d: %w", offset, err)
		}
		headers := map[string]string{
			"Content-Length": fmt.Sprintf("%d", len(chunk)),
			"Content-Range":  fmt.Sprintf("bytes %d-%d/%d", offset, end-1, size),
			"Content-Type":   "application/octet-stream",
		}
		resp, status, err := c.doUploadSessionPut(session.UploadURL, bytes.NewReader(chunk), headers)
		if err != nil {
			return nil, err
		}
		last = resp
		switch {
		case status == http.StatusAccepted || status == http.StatusOK && incompleteUpload(resp):
			offset = end
		case status == http.StatusOK || status == http.StatusCreated:
			return parseDriveItemResponse(resp, "upload")
		default:
			return nil, apierr.Graph(status, fmt.Sprintf("unexpected upload session status HTTP %d", status))
		}
	}
	if len(last) == 0 {
		return nil, fmt.Errorf("upload session completed without a DriveItem response")
	}
	return parseDriveItemResponse(last, "upload")
}

func incompleteUpload(body []byte) bool {
	var status struct {
		NextExpectedRanges []string `json:"nextExpectedRanges"`
	}
	if err := json.Unmarshal(body, &status); err != nil {
		return false
	}
	return len(status.NextExpectedRanges) > 0
}

func driveItemContentURL(prefix, folderItemID, folderPath, fileName string) string {
	return driveItemActionURL(prefix, folderItemID, folderPath, fileName, "content")
}

func driveItemCreateUploadSessionURL(prefix, folderItemID, folderPath, fileName string) string {
	return driveItemActionURL(prefix, folderItemID, folderPath, fileName, "createUploadSession")
}

func driveItemActionURL(prefix, folderItemID, folderPath, fileName, action string) string {
	root := apiRoot()
	switch {
	case folderItemID != "":
		return fmt.Sprintf("%s/%s/items/%s:/%s:/%s", root, prefix, url.PathEscape(folderItemID), url.PathEscape(fileName), action)
	case strings.Trim(folderPath, "/") != "":
		itemPath := path.Join(strings.Trim(folderPath, "/"), fileName)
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

func (c *Client) doUploadRequest(method, reqURL string, body io.Reader, headers map[string]string, authorize bool) ([]byte, error) {
	respBody, status, err := c.doUploadRaw(method, reqURL, body, headers, authorize)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		var errResp ErrorResponse
		if json.Unmarshal(respBody, &errResp) == nil && errResp.Error.Message != "" {
			return nil, apierr.Graph(status, errResp.Error.Message)
		}
		return nil, apierr.Graph(status, fmt.Sprintf("Microsoft Graph error (HTTP %d)", status))
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	return respBody, nil
}

func (c *Client) doUploadSessionPut(reqURL string, body io.Reader, headers map[string]string) ([]byte, int, error) {
	respBody, status, err := c.doUploadRaw(http.MethodPut, reqURL, body, headers, false)
	if err != nil {
		return nil, 0, err
	}
	if status >= 400 {
		var errResp ErrorResponse
		if json.Unmarshal(respBody, &errResp) == nil && errResp.Error.Message != "" {
			return nil, status, apierr.Graph(status, errResp.Error.Message)
		}
		return nil, status, apierr.Graph(status, fmt.Sprintf("Microsoft Graph error (HTTP %d)", status))
	}
	return respBody, status, nil
}

func (c *Client) doUploadRaw(method, reqURL string, body io.Reader, headers map[string]string, authorize bool) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(c.ctx, method, reqURL, body)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to create upload request: %w", err)
	}
	if authorize {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, apierr.Network("Microsoft Graph upload request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		if resp.StatusCode >= 400 {
			return nil, resp.StatusCode, apierr.WrapGraph(resp.StatusCode, "failed to read Microsoft Graph upload error response", err)
		}
		return nil, resp.StatusCode, apierr.Network("failed to read Microsoft Graph upload response", err)
	}
	return respBody, resp.StatusCode, nil
}
