package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/lcorneliussen/md365/internal/apierr"
)

func useTestGraph(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	prevBase, prevDelay := apiBaseURL, uploadRetryDelay
	apiBaseURL, uploadRetryDelay = server.URL, 0
	t.Cleanup(func() {
		apiBaseURL, uploadRetryDelay = prevBase, prevDelay
		server.Close()
	})
	return server
}

const uploadedItemJSON = `{"id":"item-1","name":"invoice.pdf","size":11,"webUrl":"https://example.test/invoice.pdf","file":{"mimeType":"application/pdf"},"parentReference":{"driveId":"drive-1","id":"folder-1","path":"/drive/root:/Invoices"}}`

func TestNormalizeConflictBehavior(t *testing.T) {
	for input, want := range map[string]ConflictBehavior{"": ConflictFail, "fail": ConflictFail, "Replace": ConflictReplace, " rename ": ConflictRename} {
		got, err := NormalizeConflictBehavior(input)
		if err != nil || got != want {
			t.Fatalf("NormalizeConflictBehavior(%q) = %q, %v", input, got, err)
		}
	}
	if _, err := NormalizeConflictBehavior("upsert"); err == nil {
		t.Fatal("expected invalid conflict error")
	}
}

func TestUploadMethodForSize(t *testing.T) {
	if UploadMethodForSize(0) != "simple" || UploadMethodForSize(simpleUploadMaxBytes) != "simple" {
		t.Fatal("files up to 4 MiB should use simple upload")
	}
	if UploadMethodForSize(simpleUploadMaxBytes+1) != "resumable" {
		t.Fatal("over 4 MiB should use resumable upload")
	}
	if uploadChunkSize%(320*1024) != 0 {
		t.Fatal("chunk size must be a multiple of 320 KiB")
	}
}

func TestSimpleUploadTargets(t *testing.T) {
	client := NewClient("token")
	tests := []struct {
		name   string
		upload func() (*DriveItem, error)
		want   string
	}{
		{"onedrive root", func() (*DriveItem, error) {
			return client.UploadMyDriveFile("", "", "invoice.pdf", strings.NewReader("hello world"), 11, "")
		}, "/me/drive/root:/invoice.pdf:/content?@microsoft.graph.conflictBehavior=fail"},
		{"onedrive folder id", func() (*DriveItem, error) {
			return client.UploadMyDriveFile("folder-1", "", "a b.pdf", strings.NewReader("hello world"), 11, "Replace")
		}, "/me/drive/items/folder-1:/a%20b.pdf:/content?@microsoft.graph.conflictBehavior=replace"},
		{"group", func() (*DriveItem, error) {
			return client.UploadGroupDriveFile("team-1", "", "/Invoices/", "invoice.pdf", strings.NewReader("hello world"), 11, ConflictRename)
		}, "/groups/team-1/drive/root:/Invoices/invoice.pdf:/content?@microsoft.graph.conflictBehavior=rename"},
		{"site", func() (*DriveItem, error) {
			return client.UploadSiteDriveFile("site-1", "", "Invoices", "invoice.pdf", strings.NewReader("hello world"), 11, ConflictFail)
		}, "/sites/site-1/drive/root:/Invoices/invoice.pdf:/content?@microsoft.graph.conflictBehavior=fail"},
		{"drive", func() (*DriveItem, error) {
			return client.UploadDriveFile("drive-1", "", "TalendosGmbH/Verwaltung/Buchhaltung/AR 2026", "RE#1.pdf", strings.NewReader("hello world"), 11, ConflictFail)
		}, "/drives/drive-1/root:/TalendosGmbH/Verwaltung/Buchhaltung/AR%202026/RE%231.pdf:/content?@microsoft.graph.conflictBehavior=fail"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var got string
			useTestGraph(t, func(w http.ResponseWriter, r *http.Request) {
				got = r.URL.RequestURI()
				body, _ := io.ReadAll(r.Body)
				if r.Method != http.MethodPut || string(body) != "hello world" {
					t.Errorf("request = %s %q", r.Method, body)
				}
				if r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Content-Type") != "application/octet-stream" {
					t.Errorf("headers = %v", r.Header)
				}
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, uploadedItemJSON)
			})
			item, err := test.upload()
			if err != nil {
				t.Fatal(err)
			}
			if item.ID != "item-1" || item.WebURL == "" {
				t.Fatalf("item = %#v", item)
			}
			if got != test.want {
				t.Fatalf("uri = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSimpleUploadEmptyFileAndErrors(t *testing.T) {
	status, response := http.StatusCreated, uploadedItemJSON
	useTestGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 || r.Header.Get("Content-Length") != "0" {
			t.Errorf("content length = %d (%q)", r.ContentLength, r.Header.Get("Content-Length"))
		}
		w.WriteHeader(status)
		fmt.Fprint(w, response)
	})
	client := NewClient("token")
	upload := func() (*DriveItem, error) {
		return client.UploadMyDriveFile("", "", "empty.txt", bytes.NewReader(nil), 0, ConflictFail)
	}
	if _, err := upload(); err != nil {
		t.Fatal(err)
	}

	status, response = http.StatusConflict, `{"error":{"code":"nameAlreadyExists","message":"Name already exists"}}`
	if _, err := upload(); apierr.As(err).Code != apierr.CodeConflict {
		t.Fatalf("conflict error = %v", err)
	}
	status, response = http.StatusForbidden, ``
	if _, err := upload(); apierr.As(err).Code != apierr.CodeForbidden {
		t.Fatalf("forbidden error = %v", err)
	}
	status, response = http.StatusOK, `{}`
	if _, err := upload(); err == nil {
		t.Fatal("expected missing DriveItem error")
	}
	if _, err := client.UploadMyDriveFile("", "", "x.txt", strings.NewReader("abc"), 2, ConflictFail); err == nil || !strings.Contains(err.Error(), "size changed") {
		t.Fatalf("size mismatch error = %v", err)
	}
}

type fakeSession struct {
	t          *testing.T
	server     *httptest.Server
	created    createUploadSessionRequest
	path       string
	ranges     []string
	received   []byte
	cancelled  bool
	onChunk    func(w http.ResponseWriter, r *http.Request, attempt int) bool
	chunkCount int
}

func newFakeSession(t *testing.T, size int64) *fakeSession {
	f := &fakeSession{t: t}
	f.server = useTestGraph(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/createUploadSession") {
			f.path = r.URL.Path
			if err := json.NewDecoder(r.Body).Decode(&f.created); err != nil {
				t.Error(err)
			}
			json.NewEncoder(w).Encode(uploadSession{UploadURL: f.server.URL + "/session?tempauth=secret"})
			return
		}
		if r.URL.Path != "/session" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("upload session URL must not receive Authorization")
		}
		switch r.Method {
		case http.MethodDelete:
			f.cancelled = true
			w.WriteHeader(http.StatusNoContent)
			return
		case http.MethodGet:
			json.NewEncoder(w).Encode(uploadSession{NextExpectedRanges: []string{fmt.Sprintf("%d-", len(f.received))}})
			return
		}
		f.chunkCount++
		if f.onChunk != nil && f.onChunk(w, r, f.chunkCount) {
			return
		}
		header := r.Header.Get("Content-Range")
		f.ranges = append(f.ranges, header)
		body, _ := io.ReadAll(r.Body)
		var start, end, total int64
		fmt.Sscanf(header, "bytes %d-%d/%d", &start, &end, &total)
		if start != int64(len(f.received)) || end-start+1 != int64(len(body)) || total != size {
			t.Errorf("unexpected range %q with %d bytes", header, len(body))
		}
		f.received = append(f.received, body...)
		if int64(len(f.received)) == size {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, uploadedItemJSON)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(uploadSession{NextExpectedRanges: []string{fmt.Sprintf("%d-", len(f.received))}})
	})
	return f
}

func TestResumableUploadSendsChunks(t *testing.T) {
	size := int64(uploadChunkSize + 1234)
	payload := bytes.Repeat([]byte("abcdefgh"), int(size)/8+1)[:size]
	session := newFakeSession(t, size)

	item, err := NewClient("token").UploadDriveFile("drive-9", "", "Archive", "large.bin", bytes.NewReader(payload), size, ConflictRename)
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "item-1" {
		t.Fatalf("item = %#v", item)
	}
	if session.path != "/drives/drive-9/root:/Archive/large.bin:/createUploadSession" {
		t.Fatalf("session path = %q", session.path)
	}
	if session.created.Item != (uploadSessionItem{ConflictBehavior: ConflictRename, Name: "large.bin"}) {
		t.Fatalf("session request = %#v", session.created)
	}
	want := []string{
		fmt.Sprintf("bytes 0-%d/%d", uploadChunkSize-1, size),
		fmt.Sprintf("bytes %d-%d/%d", uploadChunkSize, size-1, size),
	}
	if !reflect.DeepEqual(session.ranges, want) {
		t.Fatalf("ranges = %v, want %v", session.ranges, want)
	}
	if !bytes.Equal(session.received, payload) || session.cancelled {
		t.Fatal("uploaded content mismatch or session cancelled")
	}
}

func TestResumableUploadRetriesTransientFailures(t *testing.T) {
	size := int64(uploadChunkSize + 10)
	payload := make([]byte, size)
	session := newFakeSession(t, size)
	session.onChunk = func(w http.ResponseWriter, r *http.Request, attempt int) bool {
		if attempt != 2 {
			return false
		}
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	// A plain reader exercises the buffered fallback.
	if _, err := NewClient("token").UploadMyDriveFile("folder-1", "", "large.bin", io.MultiReader(bytes.NewReader(payload)), size, ConflictFail); err != nil {
		t.Fatal(err)
	}
	if session.path != "/me/drive/items/folder-1:/large.bin:/createUploadSession" {
		t.Fatalf("session path = %q", session.path)
	}
	if session.chunkCount != 3 || int64(len(session.received)) != size {
		t.Fatalf("chunks = %d, received = %d", session.chunkCount, len(session.received))
	}
}

func TestResumableUploadFailuresCancelSession(t *testing.T) {
	size := int64(uploadChunkSize + 1)
	payload := make([]byte, size)
	tests := []struct {
		name     string
		status   int
		body     string
		attempts int
	}{
		{"conflict", http.StatusConflict, `{"error":{"message":"exists"}}`, 1},
		{"exhausted retries", http.StatusBadGateway, ``, uploadRetries + 1},
		{"no progress", http.StatusAccepted, `{"nextExpectedRanges":["0-"]}`, 1},
		{"missing item", http.StatusAccepted, `{}`, 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := newFakeSession(t, size)
			session.onChunk = func(w http.ResponseWriter, r *http.Request, attempt int) bool {
				io.Copy(io.Discard, r.Body)
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
				return true
			}
			_, err := NewClient("token").UploadMyDriveFile("", "", "large.bin", bytes.NewReader(payload), size, ConflictFail)
			if err == nil {
				t.Fatal("expected upload failure")
			}
			if session.chunkCount != test.attempts || !session.cancelled {
				t.Fatalf("attempts = %d, cancelled = %v", session.chunkCount, session.cancelled)
			}
		})
	}
}

func TestUploadSessionValidation(t *testing.T) {
	response := `{}`
	useTestGraph(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, response) })
	size := int64(simpleUploadMaxBytes + 1)
	for _, body := range []string{`{}`, `{"uploadUrl":"ftp://example.test/x"}`, `not json`} {
		response = body
		if _, err := NewClient("token").UploadMyDriveFile("", "", "large.bin", bytes.NewReader(nil), size, ConflictFail); err == nil {
			t.Fatalf("expected failure for %s", body)
		}
	}
}

func TestUploadNetworkErrorHidesSessionURL(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	_, err := NewClient("token").doUpload(context.Background(), http.MethodPut, server.URL+"/?tempauth=secret", []byte("x"), nil)
	if err == nil || strings.Contains(apierr.As(err).Cause.Error(), "secret") {
		t.Fatalf("error = %v", err)
	}
}

func TestUploadValidation(t *testing.T) {
	client := NewClient("token")
	data := func() io.Reader { return strings.NewReader("data") }
	cases := map[string]func() (*DriveItem, error){
		"drive": func() (*DriveItem, error) { return client.UploadDriveFile("", "", "", "f", data(), 4, ConflictFail) },
		"group": func() (*DriveItem, error) {
			return client.UploadGroupDriveFile("", "", "", "f", data(), 4, ConflictFail)
		},
		"site": func() (*DriveItem, error) {
			return client.UploadSiteDriveFile("", "", "", "f", data(), 4, ConflictFail)
		},
		"empty":     func() (*DriveItem, error) { return client.UploadMyDriveFile("", "", "", data(), 4, ConflictFail) },
		"slash":     func() (*DriveItem, error) { return client.UploadMyDriveFile("", "", "a/b", data(), 4, ConflictFail) },
		"backslash": func() (*DriveItem, error) { return client.UploadMyDriveFile("", "", `a\b`, data(), 4, ConflictFail) },
		"dotdot":    func() (*DriveItem, error) { return client.UploadMyDriveFile("", "", "..", data(), 4, ConflictFail) },
		"folder": func() (*DriveItem, error) {
			return client.UploadMyDriveFile("", "a/../b", "f", data(), 4, ConflictFail)
		},
		"content":  func() (*DriveItem, error) { return client.UploadMyDriveFile("", "", "f", nil, 4, ConflictFail) },
		"size":     func() (*DriveItem, error) { return client.UploadMyDriveFile("", "", "f", data(), -1, ConflictFail) },
		"conflict": func() (*DriveItem, error) { return client.UploadMyDriveFile("", "", "f", data(), 4, "upsert") },
		"both": func() (*DriveItem, error) {
			return client.UploadMyDriveFile("id", "path", "f", data(), 4, ConflictFail)
		},
	}
	for name, run := range cases {
		if _, err := run(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}
