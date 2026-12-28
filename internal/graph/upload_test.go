package graph

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestNormalizeConflictBehavior(t *testing.T) {
	got, err := NormalizeConflictBehavior("")
	if err != nil || got != ConflictFail {
		t.Fatalf("default = %q, err=%v", got, err)
	}
	got, err = NormalizeConflictBehavior("Replace")
	if err != nil || got != ConflictReplace {
		t.Fatalf("replace = %q, err=%v", got, err)
	}
	if _, err := NormalizeConflictBehavior("upsert"); err == nil {
		t.Fatal("expected invalid conflict error")
	}
}

func TestUploadMethodForSize(t *testing.T) {
	if UploadMethodForSize(simpleUploadMaxBytes) != "simple" {
		t.Fatal("4 MiB should use simple upload")
	}
	if UploadMethodForSize(simpleUploadMaxBytes+1) != "resumable" {
		t.Fatal("over 4 MiB should use resumable upload")
	}
}

func TestDriveItemActionURL(t *testing.T) {
	root := driveItemContentURL("me/drive", "", "", "invoice.pdf")
	wantRoot := baseURL + "/me/drive/root:/invoice.pdf:/content"
	if root != wantRoot {
		t.Fatalf("root URL = %q, want %q", root, wantRoot)
	}

	nested := driveItemCreateUploadSessionURL("drives/drive-1", "", "Verwaltung/Buchhaltung/AR 2026", "invoice.pdf")
	if !strings.Contains(nested, "/drives/drive-1/root:/Verwaltung/Buchhaltung/AR%202026/invoice.pdf:/createUploadSession") {
		t.Fatalf("nested URL = %q", nested)
	}

	byID := driveItemContentURL("me/drive", "folder-1", "", "report.pdf")
	wantID := baseURL + "/me/drive/items/folder-1:/report.pdf:/content"
	if byID != wantID {
		t.Fatalf("item URL = %q, want %q", byID, wantID)
	}
}

func TestUploadMyDriveFileSimple(t *testing.T) {
	var sawURI string
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawURI = r.URL.RequestURI()
		body, _ = io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			t.Fatalf("content-type = %q", r.Header.Get("Content-Type"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"item-1","name":"invoice.pdf","size":11,"webUrl":"https://example.test/invoice.pdf","file":{"mimeType":"application/pdf"},"parentReference":{"driveId":"drive-1","path":"/drive/root:/Invoices"}}`))
	}))
	defer server.Close()

	prev := apiBaseURL
	apiBaseURL = server.URL
	t.Cleanup(func() { apiBaseURL = prev })

	item, err := NewClient("token").UploadMyDriveFile("", "Invoices", "invoice.pdf", strings.NewReader("hello world"), 11, ConflictFail)
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "item-1" || item.Name != "invoice.pdf" {
		t.Fatalf("item = %#v", item)
	}
	if !strings.Contains(sawURI, "/me/drive/root:/Invoices/invoice.pdf:/content") {
		t.Fatalf("uri = %q", sawURI)
	}
	if !strings.Contains(sawURI, "conflictBehavior=fail") {
		t.Fatalf("uri = %q", sawURI)
	}
	if string(body) != "hello world" {
		t.Fatalf("body = %q", body)
	}
}

func TestUploadDriveFileResumable(t *testing.T) {
	size := int64(simpleUploadMaxBytes + 1)
	payload := bytes.Repeat([]byte("a"), int(size))

	uploadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Fatal("upload URL must not receive Authorization")
		}
		wantRange := "bytes 0-" + strconv.FormatInt(size-1, 10) + "/" + strconv.FormatInt(size, 10)
		if r.Header.Get("Content-Range") != wantRange {
			t.Fatalf("content-range = %q, want %q", r.Header.Get("Content-Range"), wantRange)
		}
		body, _ := io.ReadAll(r.Body)
		if int64(len(body)) != size {
			t.Fatalf("chunk size = %d, want %d", len(body), size)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"large-1","name":"large.bin","size":` + strconv.FormatInt(size, 10) + `,"file":{"mimeType":"application/octet-stream"}}`))
	}))
	defer uploadServer.Close()

	graphServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/createUploadSession") {
			t.Fatalf("unexpected graph request %s %s", r.Method, r.URL.Path)
		}
		if !strings.Contains(r.URL.Path, "/drives/drive-9/root:/Archive/large.bin:/createUploadSession") {
			t.Fatalf("path = %q", r.URL.Path)
		}
		var sessionReq createUploadSessionRequest
		if err := json.NewDecoder(r.Body).Decode(&sessionReq); err != nil {
			t.Fatal(err)
		}
		if sessionReq.Item.ConflictBehavior != ConflictRename || sessionReq.Item.Name != "large.bin" {
			t.Fatalf("session item = %#v", sessionReq.Item)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(uploadSession{UploadURL: uploadServer.URL + "/upload"})
	}))
	defer graphServer.Close()

	prev := apiBaseURL
	apiBaseURL = graphServer.URL
	t.Cleanup(func() { apiBaseURL = prev })

	item, err := NewClient("token").UploadDriveFile("drive-9", "", "Archive", "large.bin", bytes.NewReader(payload), size, ConflictRename)
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "large-1" {
		t.Fatalf("item = %#v", item)
	}
}

func TestUploadValidation(t *testing.T) {
	client := NewClient("token")
	if _, err := client.UploadDriveFile("", "", "", "file.txt", strings.NewReader("data"), 4, ConflictFail); err == nil {
		t.Fatal("expected missing drive ID error")
	}
	if _, err := client.UploadMyDriveFile("", "", "a/b.txt", strings.NewReader("data"), 4, ConflictFail); err == nil {
		t.Fatal("expected path separator error")
	}
	if _, err := client.UploadMyDriveFile("folder", "path", "file.txt", strings.NewReader("data"), 4, ConflictFail); err == nil {
		t.Fatal("expected mutually exclusive folder selectors")
	}
}

func TestIncompleteUploadDetection(t *testing.T) {
	if !incompleteUpload([]byte(`{"nextExpectedRanges":["5-"]}`)) {
		t.Fatal("expected incomplete upload")
	}
	if incompleteUpload([]byte(`{"id":"item-1","name":"done.bin"}`)) {
		t.Fatal("complete DriveItem should not look incomplete")
	}
}

func TestSimpleUploadHelperStillParsesConflictQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"item-9","name":"note.txt","size":4,"file":{"mimeType":"text/plain"}}`))
	}))
	defer server.Close()

	reqURL := server.URL + "/drives/drive-1/root:/Verwaltung/Buchhaltung/AR%202026/note.txt:/content?@microsoft.graph.conflictBehavior=rename"
	resp, err := NewClient("token").doUploadRequest(http.MethodPut, reqURL, strings.NewReader("note"), map[string]string{
		"Content-Type":   "application/octet-stream",
		"Content-Length": strconv.Itoa(4),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	item, err := parseDriveItemResponse(resp, "upload")
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "item-9" {
		t.Fatalf("item = %#v", item)
	}
}
