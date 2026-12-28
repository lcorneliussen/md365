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
	"strings"

	"github.com/lcorneliussen/md365/internal/apierr"
)

type hashedDriveItem struct {
	DriveItem
	ETag string `json:"eTag,omitempty"`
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

// uploadVerifier confirms a resumable upload whose final chunk outcome is unknown.
// It compares the destination with a snapshot taken before that chunk was sent.
type uploadVerifier struct {
	client      *Client
	itemURL     string
	conflict    ConflictBehavior
	size        int64
	prepared    bool
	snapshotted bool
	before      *hashedDriveItem
}

func (v *uploadVerifier) prepare() {
	if v.prepared {
		return
	}
	v.prepared = true
	// A renamed upload has an unpredictable name and cannot be told apart
	// from an identical file that was already in the folder.
	if v.conflict == ConflictRename {
		return
	}
	before, err := v.lookup()
	if err != nil {
		return
	}
	v.before, v.snapshotted = before, true
}

func (v *uploadVerifier) lookup() (*hashedDriveItem, error) {
	resp, err := v.client.doRequest(http.MethodGet, v.itemURL, nil)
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
	if item.ID == "" {
		return nil, fmt.Errorf("destination lookup did not return a DriveItem")
	}
	return &item, nil
}

func (v *uploadVerifier) changed(item *hashedDriveItem) bool {
	if v.before == nil || v.before.ID != item.ID {
		return true
	}
	return v.before.ETag != "" && item.ETag != "" && v.before.ETag != item.ETag
}

func (v *uploadVerifier) confirm(content io.ReaderAt, cause error) (*DriveItem, error) {
	unknown := &apierr.Error{
		Code:    apierr.CodeGraph,
		Message: "Microsoft Graph did not confirm the final upload chunk; the file may have been uploaded",
		Hint:    "Check the destination folder before retrying the upload",
		Cause:   cause,
	}
	if !v.snapshotted {
		return nil, unknown
	}
	var local *contentHashes
	for attempt := 1; attempt <= uploadRetries; attempt++ {
		item, err := v.lookup()
		if err != nil && !retryableChunk(err) {
			return nil, unknown
		}
		if item != nil && v.changed(item) && item.Size == v.size && item.hasHash() {
			if local == nil {
				hashes, err := hashContent(content, v.size)
				if err != nil {
					return nil, unknown
				}
				local = &hashes
			}
			if local.matches(*item) {
				return item.driveItem(), nil
			}
		}
		if attempt < uploadRetries {
			if err := waitForRetry(v.client.ctx, 0, attempt); err != nil {
				return nil, unknown
			}
		}
	}
	return nil, unknown
}

func driveItemURL(prefix, folderItemID, folderPath, fileName string) string {
	return strings.TrimSuffix(driveItemActionURL(prefix, folderItemID, folderPath, fileName, "content"), ":/content")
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
