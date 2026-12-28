package graph

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/lcorneliussen/md365/internal/apierr"
)

type hashedDriveItem struct {
	DriveItem
	File *struct {
		MimeType string `json:"mimeType,omitempty"`
		Hashes   struct {
			QuickXor string `json:"quickXorHash"`
			SHA1     string `json:"sha1Hash"`
			SHA256   string `json:"sha256Hash"`
		} `json:"hashes"`
	} `json:"file,omitempty"`
}

func (h hashedDriveItem) driveItem() *DriveItem {
	item := h.DriveItem
	item.File = &FileFacet{MimeType: h.File.MimeType}
	return &item
}

func (h hashedDriveItem) hasHash() bool {
	if h.File == nil {
		return false
	}
	hashes := h.File.Hashes
	return hashes.QuickXor != "" || hashes.SHA1 != "" || hashes.SHA256 != ""
}

type contentHashes struct {
	quickXor, sha1, sha256 string
}

func (c contentHashes) matches(h hashedDriveItem) bool {
	hashes := h.File.Hashes
	switch {
	case hashes.SHA256 != "":
		return strings.EqualFold(hashes.SHA256, c.sha256)
	case hashes.SHA1 != "":
		return strings.EqualFold(hashes.SHA1, c.sha1)
	case hashes.QuickXor != "":
		return hashes.QuickXor == c.quickXor
	}
	return false
}

func hashContent(content io.ReaderAt, size int64) (contentHashes, error) {
	quick, s1, s256 := &quickXorHash{}, sha1.New(), sha256.New()
	if _, err := io.Copy(io.MultiWriter(quick, s1, s256), io.NewSectionReader(content, 0, size)); err != nil {
		return contentHashes{}, err
	}
	return contentHashes{
		quickXor: quick.sum(),
		sha1:     hex.EncodeToString(s1.Sum(nil)),
		sha256:   hex.EncodeToString(s256.Sum(nil)),
	}, nil
}

// confirmUpload looks for a destination file whose content matches the upload
// after the outcome of the final upload-session chunk became unknown.
func (c *Client) confirmUpload(itemURL, childrenURL string, conflict ConflictBehavior, content io.ReaderAt, size int64, cause error) (*DriveItem, error) {
	unknown := &apierr.Error{
		Code:    apierr.CodeGraph,
		Message: "Microsoft Graph did not confirm the final upload chunk; the file may have been uploaded",
		Hint:    "Check the destination folder before retrying the upload",
		Cause:   cause,
	}
	var local *contentHashes
	for attempt := 1; attempt <= uploadRetries; attempt++ {
		candidates, err := c.uploadCandidates(itemURL, childrenURL, conflict, size)
		if err != nil {
			if !retryableChunk(err) {
				return nil, unknown
			}
		} else {
			pending := false
			var matches []hashedDriveItem
			for _, candidate := range candidates {
				if !candidate.hasHash() {
					pending = true
					continue
				}
				if local == nil {
					hashes, err := hashContent(content, size)
					if err != nil {
						return nil, unknown
					}
					local = &hashes
				}
				if local.matches(candidate) {
					matches = append(matches, candidate)
				}
			}
			if len(matches) == 1 && !pending {
				return matches[0].driveItem(), nil
			}
			if len(matches) > 1 || (len(candidates) > 0 && !pending) {
				return nil, unknown
			}
		}
		if attempt < uploadRetries {
			if err := waitForRetry(c.ctx, 0, attempt); err != nil {
				return nil, unknown
			}
		}
	}
	return nil, unknown
}

func (c *Client) uploadCandidates(itemURL, childrenURL string, conflict ConflictBehavior, size int64) ([]hashedDriveItem, error) {
	var items []hashedDriveItem
	if conflict == ConflictRename {
		// A renamed upload has an unpredictable name, so scan the folder.
		const scanLimit = 2000
		listed, err := listPaged[hashedDriveItem](c, childrenURL+"?$top=999", scanLimit)
		if err != nil {
			return nil, err
		}
		if len(listed) == scanLimit {
			return nil, fmt.Errorf("destination folder is too large to verify the upload")
		}
		items = listed
	} else {
		resp, err := c.doRequest(http.MethodGet, itemURL, nil)
		if err != nil {
			if apierr.As(err).Code == apierr.CodeNotFound {
				return nil, nil
			}
			return nil, err
		}
		var item hashedDriveItem
		if err := json.Unmarshal(resp, &item); err != nil {
			return nil, err
		}
		items = []hashedDriveItem{item}
	}
	var candidates []hashedDriveItem
	for _, item := range items {
		if item.ID != "" && item.File != nil && item.Size == size {
			candidates = append(candidates, item)
		}
	}
	return candidates, nil
}

func driveItemURL(prefix, folderItemID, folderPath, fileName string) string {
	return strings.TrimSuffix(driveItemActionURL(prefix, folderItemID, folderPath, fileName, "content"), ":/content")
}

func driveChildrenURL(prefix, folderItemID, folderPath string) string {
	switch {
	case folderItemID != "":
		return fmt.Sprintf("%s/%s/items/%s/children", apiRoot(), prefix, url.PathEscape(folderItemID))
	case folderPath != "":
		return fmt.Sprintf("%s/%s/root:/%s:/children", apiRoot(), prefix, escapeDrivePath(folderPath))
	default:
		return fmt.Sprintf("%s/%s/root/children", apiRoot(), prefix)
	}
}

// quickXorHash implements the OneDrive and SharePoint file hash.
type quickXorHash struct {
	data   [20]byte
	shift  int
	length uint64
}

func (q *quickXorHash) Write(p []byte) (int, error) {
	for _, b := range p {
		index := q.shift / 8
		value := uint16(b) << (q.shift % 8)
		q.data[index] ^= byte(value)
		q.data[(index+1)%len(q.data)] ^= byte(value >> 8)
		q.shift = (q.shift + 11) % 160
	}
	q.length += uint64(len(p))
	return len(p), nil
}

func (q *quickXorHash) sum() string {
	out := q.data
	var length [8]byte
	binary.LittleEndian.PutUint64(length[:], q.length)
	for i, b := range length {
		out[len(out)-len(length)+i] ^= b
	}
	return base64.StdEncoding.EncodeToString(out[:])
}
