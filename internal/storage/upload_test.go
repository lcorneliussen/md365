package storage

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lcorneliussen/md365/internal/apierr"
	"github.com/lcorneliussen/md365/internal/config"
	"github.com/lcorneliussen/md365/internal/graph"
)

func localFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type redirectTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (r redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme, clone.URL.Host = r.target.Scheme, r.target.Host
	return r.base.RoundTrip(clone)
}

func fakeGraph(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	target, _ := url.Parse(server.URL)
	prevTransport, prevClient := http.DefaultTransport, uploadClientFor
	http.DefaultTransport = redirectTransport{target: target, base: prevTransport}
	uploadClientFor = func(*config.Config, string) (*graph.Client, error) { return graph.NewClient("token"), nil }
	t.Cleanup(func() {
		http.DefaultTransport, uploadClientFor = prevTransport, prevClient
		server.Close()
	})
}

func TestPlanUploadDefaults(t *testing.T) {
	path := localFile(t, "invoice.pdf", "pdf-bytes")
	plan, err := PlanUpload(UploadOptions{LocalPath: path, FolderPath: "/TalendosGmbH/Verwaltung/Buchhaltung/AR 2026/"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"local_path":        path,
		"remote_name":       "invoice.pdf",
		"folder_path":       "TalendosGmbH/Verwaltung/Buchhaltung/AR 2026",
		"destination":       "/TalendosGmbH/Verwaltung/Buchhaltung/AR 2026/invoice.pdf",
		"conflict_behavior": "fail",
		"upload_method":     "simple",
		"size_bytes":        int64(9),
	}
	for key, value := range want {
		if plan[key] != value {
			t.Errorf("%s = %#v, want %#v", key, plan[key], value)
		}
	}

	plan, err = PlanUpload(UploadOptions{LocalPath: path, FolderID: "folder-1", RemoteName: "remote.pdf", Conflict: "replace"})
	if err != nil {
		t.Fatal(err)
	}
	if plan["folder_item_id"] != "folder-1" || plan["remote_name"] != "remote.pdf" || plan["conflict_behavior"] != "replace" {
		t.Fatalf("plan = %#v", plan)
	}
	if _, ok := plan["destination"]; ok {
		t.Fatalf("item-id plan should not invent a destination path: %#v", plan)
	}
}

func TestPlanUploadDetectsLargeFiles(t *testing.T) {
	path := localFile(t, "large.bin", "")
	if err := os.Truncate(path, 4*1024*1024+1); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanUpload(UploadOptions{LocalPath: path})
	if err != nil {
		t.Fatal(err)
	}
	if plan["upload_method"] != "resumable" || plan["destination"] != "/large.bin" {
		t.Fatalf("plan = %#v", plan)
	}
}

func TestPlanUploadRejectsInvalidInput(t *testing.T) {
	path := localFile(t, "a.txt", "x")
	dir := filepath.Dir(path)
	tests := []struct {
		name string
		opts UploadOptions
		code string
	}{
		{"missing argument", UploadOptions{}, apierr.CodeUsage},
		{"missing file", UploadOptions{LocalPath: filepath.Join(dir, "nope.txt")}, apierr.CodeNotFound},
		{"directory", UploadOptions{LocalPath: dir}, apierr.CodeUsage},
		{"both folders", UploadOptions{LocalPath: path, FolderPath: "A", FolderID: "id-1"}, apierr.CodeUsage},
		{"bad conflict", UploadOptions{LocalPath: path, Conflict: "upsert"}, apierr.CodeUsage},
		{"slash in name", UploadOptions{LocalPath: path, RemoteName: "a/b.txt"}, apierr.CodeUsage},
		{"backslash in name", UploadOptions{LocalPath: path, RemoteName: `a\b.txt`}, apierr.CodeUsage},
		{"blank name", UploadOptions{LocalPath: path, RemoteName: "  "}, apierr.CodeUsage},
		{"dot name", UploadOptions{LocalPath: path, RemoteName: ".."}, apierr.CodeUsage},
		{"parent folder", UploadOptions{LocalPath: path, FolderPath: "A/../B"}, apierr.CodeUsage},
		{"empty segment", UploadOptions{LocalPath: path, FolderPath: "A//B"}, apierr.CodeUsage},
	}
	if _, err := os.Stat(os.DevNull); err == nil {
		tests = append(tests, struct {
			name string
			opts UploadOptions
			code string
		}{"device", UploadOptions{LocalPath: os.DevNull}, apierr.CodeUsage})
	}
	for _, test := range tests {
		_, err := PlanUpload(test.opts)
		if err == nil || apierr.As(err).Code != test.code {
			t.Errorf("%s: error = %v, want code %s", test.name, err, test.code)
		}
	}
}

func TestUploadOneDriveReturnsMetadata(t *testing.T) {
	path := localFile(t, "invoice.pdf", "pdf")
	var uri, body string
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		uri = r.URL.RequestURI()
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"id":"item-1","name":"invoice 1.pdf","size":3,"webUrl":"https://example.test/i","file":{"mimeType":"application/pdf"},"parentReference":{"driveId":"drive-1","id":"folder-1","path":"/drive/root:/Invoices/AR%202026"}}`)
	})
	info, err := UploadOneDrive(nil, "work", UploadOptions{LocalPath: path, FolderPath: "Invoices/AR 2026", Conflict: "rename"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(uri, "/me/drive/root:/Invoices/AR%202026/invoice.pdf:/content") || body != "pdf" {
		t.Fatalf("request = %q %q", uri, body)
	}
	if info.ID != "item-1" || info.Name != "invoice 1.pdf" || info.Account != "work" || info.Type != "file" || info.Size != 3 {
		t.Fatalf("info = %#v", info)
	}
	if info.Path != "/Invoices/AR 2026/invoice 1.pdf" || info.ParentID != "folder-1" || info.DriveID != "drive-1" || info.WebURL == "" {
		t.Fatalf("location = %#v", info)
	}
	if info.ConflictBehavior != "rename" || info.UploadMethod != "simple" || info.LocalPath != path {
		t.Fatalf("upload details = %#v", info)
	}
}

func TestUploadSharePointRoutesSelectors(t *testing.T) {
	path := localFile(t, "invoice.pdf", "pdf")
	var uri string
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		uri = r.URL.Path
		fmt.Fprint(w, `{"id":"item-1","name":"invoice.pdf","size":3,"file":{}}`)
	})
	tests := []struct {
		team, site, drive, want string
	}{
		{team: "team-1", want: "/v1.0/groups/team-1/drive/root:/A/invoice.pdf:/content"},
		{site: "site-1", want: "/v1.0/sites/site-1/drive/root:/A/invoice.pdf:/content"},
		{drive: "drive-1", want: "/v1.0/drives/drive-1/root:/A/invoice.pdf:/content"},
	}
	for _, test := range tests {
		info, err := UploadSharePoint(nil, "work", test.team, test.site, test.drive, UploadOptions{LocalPath: path, FolderPath: "A"})
		if err != nil {
			t.Fatal(err)
		}
		if uri != test.want {
			t.Errorf("uri = %q, want %q", uri, test.want)
		}
		if info.Path != "/A/invoice.pdf" || info.DriveID != test.drive {
			t.Errorf("fallback location = %#v", info)
		}
	}
	info, err := UploadSharePoint(nil, "work", "", "", "drive-1", UploadOptions{LocalPath: path, FolderID: "folder-9"})
	if err != nil {
		t.Fatal(err)
	}
	if info.ParentID != "folder-9" || info.Path != "" {
		t.Fatalf("item-id fallback = %#v", info)
	}
	for _, ids := range [][3]string{{}, {"t", "s", ""}} {
		if _, err := UploadSharePoint(nil, "work", ids[0], ids[1], ids[2], UploadOptions{LocalPath: path}); apierr.As(err).Code != apierr.CodeUsage {
			t.Errorf("selectors %v: error = %v", ids, err)
		}
	}
}

func TestUploadErrorsCarryHints(t *testing.T) {
	path := localFile(t, "invoice.pdf", "pdf")
	status := http.StatusConflict
	fakeGraph(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, `{"error":{"message":"nope"}}`)
	})
	_, err := UploadOneDrive(nil, "work", UploadOptions{LocalPath: path})
	if e := apierr.As(err); e.Code != apierr.CodeConflict || !strings.Contains(e.Hint, "--conflict replace") {
		t.Fatalf("conflict = %#v", e)
	}
	status = http.StatusForbidden
	_, err = UploadSharePoint(nil, "work", "", "", "drive-1", UploadOptions{LocalPath: path})
	if e := apierr.As(err); e.Code != apierr.CodeForbidden || !strings.Contains(e.Hint, "Files.ReadWrite.All") {
		t.Fatalf("forbidden = %#v", e)
	}
	_, err = UploadOneDrive(nil, "work", UploadOptions{LocalPath: path})
	if e := apierr.As(err); !strings.Contains(e.Hint, `"onedrive upload"`) {
		t.Fatalf("forbidden = %#v", e)
	}
	status = http.StatusNotFound
	_, err = UploadOneDrive(nil, "work", UploadOptions{LocalPath: path})
	if e := apierr.As(err); e.Code != apierr.CodeNotFound || e.Hint != "" {
		t.Fatalf("not found = %#v", e)
	}
}
