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
	item := func(id, name, hash string) string {
		file := `"file":{"mimeType":"application/pdf"}`
		if hash != "" {
			file = fmt.Sprintf(`"file":{"mimeType":"application/pdf","hashes":{"quickXorHash":%q}}`, hash)
		}
		return fmt.Sprintf(`{"id":%q,"name":%q,"size":%d,%s}`, id, name, size, file)
	}
	tests := []struct {
		name         string
		conflict     ConflictBehavior
		statusFails  bool
		lookup       string
		lookupStatus int
		wantID       string
		wantPath     string
	}{
		{name: "committed", conflict: ConflictFail, lookup: item("item-1", "a.pdf", hashes.quickXor), wantID: "item-1", wantPath: "/me/drive/root:/Docs/a.pdf"},
		{name: "status unavailable then 404", conflict: ConflictReplace, statusFails: true, lookup: item("item-1", "a.pdf", hashes.quickXor), wantID: "item-1", wantPath: "/me/drive/root:/Docs/a.pdf"},
		{name: "different content", conflict: ConflictReplace, lookup: item("item-1", "a.pdf", "other")},
		{name: "absent", conflict: ConflictFail, lookupStatus: http.StatusNotFound, lookup: `{"error":{"message":"missing"}}`},
		{name: "no hash", conflict: ConflictFail, lookup: item("item-1", "a.pdf", "")},
		{name: "renamed", conflict: ConflictRename, lookup: `{"value":[` + item("old", "a.pdf", "other") + `,` + item("new", "a 1.pdf", hashes.quickXor) + `]}`, wantID: "new", wantPath: "/me/drive/root:/Docs:/children"},
		{name: "rename ambiguous", conflict: ConflictRename, lookup: `{"value":[` + item("one", "a.pdf", hashes.quickXor) + `,` + item("two", "a 1.pdf", hashes.quickXor) + `]}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var base, lookedUp string
			chunks, statuses := 0, 0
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
					statuses++
					if test.statusFails {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					w.WriteHeader(http.StatusNotFound)
				case r.URL.Path == "/session":
					w.WriteHeader(http.StatusNotFound)
				default:
					lookedUp = r.URL.Path
					if test.lookupStatus != 0 {
						w.WriteHeader(test.lookupStatus)
					}
					fmt.Fprint(w, test.lookup)
				}
			})
			base = server.URL

			got, err := NewClient("token").UploadMyDriveFile("", "Docs", "a.pdf", bytes.NewReader(payload), size, test.conflict)
			if test.wantID == "" {
				e := apierr.As(err)
				if err == nil || e.Code != apierr.CodeGraph || !strings.Contains(e.Hint, "Check the destination folder") {
					t.Fatalf("error = %#v", e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != test.wantID || got.File == nil || got.File.MimeType != "application/pdf" {
				t.Fatalf("item = %#v", got)
			}
			if lookedUp != test.wantPath {
				t.Fatalf("lookup path = %q, want %q", lookedUp, test.wantPath)
			}
			if statuses != 1 {
				t.Fatalf("status queries = %d", statuses)
			}
		})
	}
}

func TestUploadVerificationURLs(t *testing.T) {
	if got := driveItemURL("me/drive", "id", "", "a.pdf"); got != baseURL+"/me/drive/items/id:/a.pdf" {
		t.Fatalf("item URL = %q", got)
	}
	if got := driveChildrenURL("me/drive", "id", ""); got != baseURL+"/me/drive/items/id/children" {
		t.Fatalf("children URL = %q", got)
	}
	if got := driveChildrenURL("me/drive", "", ""); got != baseURL+"/me/drive/root/children" {
		t.Fatalf("root children URL = %q", got)
	}
}
