package graph

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/lcorneliussen/md365/internal/apierr"
)

func TestQuickXorHash(t *testing.T) {
	for input, want := range map[string]string{
		"":                         "AAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"Sg==":                     "SgAAAAAAAAAAAAAAAQAAAAAAAAA=",
		"2fuxhBJXtpWFe8dOfdGeHw==": "O9tHLAghgSvYohKFyMMxnNCHaHg=",
		"NbYXsp5/K6mR+NmHwExjvWeWDJFnXTKWVlzYHoesp2E=": "wjuAuWDiq04qDt1R8hHWDDcwVoQ=",
	} {
		data, _ := base64.StdEncoding.DecodeString(input)
		hash := &quickXorHash{}
		half := len(data) / 2
		hash.Write(data[:half])
		hash.Write(data[half:])
		if got := hash.sum(); got != want {
			t.Errorf("quickXorHash(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestResumableUploadConfirmsLostFinalResponse(t *testing.T) {
	size := int64(simpleUploadMaxBytes + 1)
	payload := bytes.Repeat([]byte{7}, int(size))
	hashes, err := hashContent(bytes.NewReader(payload), size)
	if err != nil {
		t.Fatal(err)
	}
	item := func(etag, hash string) string {
		file := `"file":{"mimeType":"application/pdf"}`
		if hash != "" {
			file = fmt.Sprintf(`"file":{"mimeType":"application/pdf","hashes":{"quickXorHash":%q}}`, hash)
		}
		return fmt.Sprintf(`{"id":"item-1","eTag":%q,"name":"a.pdf","size":%d,%s}`, etag, size, file)
	}
	old, uploaded := item("v1", "other"), item("v2", hashes.quickXor)
	tests := []struct {
		name        string
		conflict    ConflictBehavior
		statusFails bool
		before      string
		after       []string
		confirmed   bool
	}{
		{name: "committed", conflict: ConflictFail, after: []string{uploaded}, confirmed: true},
		{name: "status unavailable then 404", conflict: ConflictReplace, statusFails: true, before: old, after: []string{uploaded}, confirmed: true},
		{name: "replace visible later", conflict: ConflictReplace, before: old, after: []string{old, uploaded}, confirmed: true},
		{name: "identical file already present", conflict: ConflictReplace, before: item("v1", hashes.quickXor), after: []string{item("v1", hashes.quickXor)}},
		{name: "different content", conflict: ConflictReplace, before: old, after: []string{item("v2", "other")}},
		{name: "absent", conflict: ConflictFail, after: []string{""}},
		{name: "no hash", conflict: ConflictFail, after: []string{item("v2", "")}},
		{name: "rename is not inferred", conflict: ConflictRename, after: []string{uploaded}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var base string
			chunks, lookups := 0, 0
			server := useTestGraph(t, func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				switch {
				case strings.HasSuffix(r.URL.Path, "/createUploadSession"):
					json.NewEncoder(w).Encode(uploadSession{UploadURL: base + "/session"})
				case r.URL.Path == "/session" && r.Method == http.MethodPut:
					chunks++
					if chunks == 1 {
						w.WriteHeader(http.StatusGatewayTimeout)
						return
					}
					w.WriteHeader(http.StatusNotFound)
				case r.URL.Path == "/session" && r.Method == http.MethodGet:
					if test.statusFails {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					w.WriteHeader(http.StatusNotFound)
				case r.URL.Path == "/session":
					w.WriteHeader(http.StatusNotFound)
				default:
					if r.URL.Path != "/me/drive/root:/Docs/a.pdf" {
						t.Errorf("lookup path = %q", r.URL.Path)
					}
					body := test.before
					if chunks > 0 {
						body = test.after[min(lookups, len(test.after)-1)]
						lookups++
					}
					if body == "" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					fmt.Fprint(w, body)
				}
			})
			base = server.URL

			got, err := NewClient("token").UploadMyDriveFile("", "Docs", "a.pdf", bytes.NewReader(payload), size, test.conflict)
			if !test.confirmed {
				e := apierr.As(err)
				if err == nil || e.Code != apierr.CodeGraph || !strings.Contains(e.Hint, "Check the destination folder") {
					t.Fatalf("error = %#v", e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != "item-1" || got.File == nil || got.File.MimeType != "application/pdf" {
				t.Fatalf("item = %#v", got)
			}
		})
	}
}

func TestUploadVerificationURL(t *testing.T) {
	if got := driveItemURL("me/drive", "id", "", "a.pdf"); got != baseURL+"/me/drive/items/id:/a.pdf" {
		t.Fatalf("item URL = %q", got)
	}
}
