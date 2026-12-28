package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lcorneliussen/md365/internal/apierr"
	"github.com/lcorneliussen/md365/internal/commandmeta"
	"github.com/lcorneliussen/md365/internal/config"
	"github.com/lcorneliussen/md365/internal/output"
	"github.com/lcorneliussen/md365/internal/storage"
	"github.com/spf13/cobra"
)

func TestStorageLimitDefaultsAreIndependent(t *testing.T) {
	if filesSearchLimit != 25 {
		t.Fatalf("files search limit = %d, want 25", filesSearchLimit)
	}
	if storageLimit != 100 {
		t.Fatalf("storage list limit = %d, want 100", storageLimit)
	}
	if loopLimit != 25 {
		t.Fatalf("Loop search limit = %d, want 25", loopLimit)
	}
}

func TestUploadCommandsExposeLocalFileArgument(t *testing.T) {
	for _, command := range []*cobra.Command{oneDriveUploadCmd, sharePointUploadCmd} {
		if command.Use != "upload LOCAL_FILE" {
			t.Fatalf("%s use = %q", command.CommandPath(), command.Use)
		}
		if conflict := command.Flags().Lookup("conflict"); conflict == nil || conflict.DefValue != "fail" {
			t.Fatalf("%s --conflict = %#v", command.CommandPath(), conflict)
		}
		for _, flag := range []string{"account", "path", "item-id", "name"} {
			if command.Flags().Lookup(flag) == nil {
				t.Fatalf("%s missing --%s", command.CommandPath(), flag)
			}
		}
		if err := command.Args(command, nil); apierr.As(err).Code != apierr.CodeUsage {
			t.Fatalf("%s missing argument = %v", command.CommandPath(), err)
		}
	}
}

func setupUpload(t *testing.T, format output.Format) *bytes.Buffer {
	t.Helper()
	prev := []string{storageAccount, storagePath, storageItemID, storageTeamID, storageSiteID, storageDriveID, storageConflict, storageRemoteName}
	prevWriter, prevCfg, prevOne, prevShare := writer, cfg, uploadOneDrive, uploadSharePoint
	t.Cleanup(func() {
		storageAccount, storagePath, storageItemID, storageTeamID = prev[0], prev[1], prev[2], prev[3]
		storageSiteID, storageDriveID, storageConflict, storageRemoteName = prev[4], prev[5], prev[6], prev[7]
		writer, cfg, uploadOneDrive, uploadSharePoint = prevWriter, prevCfg, prevOne, prevShare
	})
	storageAccount, storagePath, storageItemID, storageTeamID = "talendos", "", "", ""
	storageSiteID, storageDriveID, storageConflict, storageRemoteName = "", "", "fail", ""
	cfg = testSafetyConfig()
	out := &bytes.Buffer{}
	writer = output.New(output.Options{Format: format, Stdout: out, Stderr: out})
	for _, command := range []*cobra.Command{oneDriveUploadCmd, sharePointUploadCmd} {
		command.SetOut(out)
		t.Cleanup(func() { command.SetOut(nil) })
	}
	return out
}

func uploadedFixture() *storage.UploadInfo {
	return &storage.UploadInfo{
		ItemInfo: storage.ItemInfo{ID: "item-1", DriveID: "drive-1", Account: "talendos", Name: "invoice.pdf", Type: "file", Size: 3, WebURL: "https://example.test/i"},
		ParentID: "folder-1", Path: "/Invoices/invoice.pdf", ConflictBehavior: "fail", UploadMethod: "simple", LocalPath: "invoice.pdf",
	}
}

func TestOneDriveUploadCommand(t *testing.T) {
	out := setupUpload(t, output.FormatJSON)
	storagePath, storageRemoteName, storageConflict = "Invoices", "renamed.pdf", "replace"
	var got storage.UploadOptions
	uploadOneDrive = func(_ *config.Config, account string, opts storage.UploadOptions) (*storage.UploadInfo, error) {
		if account != "talendos" {
			t.Errorf("account = %q", account)
		}
		got = opts
		return uploadedFixture(), nil
	}
	if err := oneDriveUploadCmd.RunE(oneDriveUploadCmd, []string{"invoice.pdf"}); err != nil {
		t.Fatal(err)
	}
	want := storage.UploadOptions{LocalPath: "invoice.pdf", FolderPath: "Invoices", RemoteName: "renamed.pdf", Conflict: "replace"}
	if got != want {
		t.Fatalf("options = %#v", got)
	}
	var response struct {
		OK          bool                `json:"ok"`
		Data        storage.UploadInfo  `json:"data"`
		Meta        map[string]any      `json:"meta"`
		Breadcrumbs []output.Breadcrumb `json:"breadcrumbs"`
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.OK || response.Data.ID != "item-1" || response.Data.Path != "/Invoices/invoice.pdf" || response.Meta["storage"] != "onedrive" {
		t.Fatalf("response = %s", out)
	}
	if response.Breadcrumbs[0].Command != "md365 onedrive list --account talendos --item-id folder-1 --json" {
		t.Fatalf("breadcrumb = %q", response.Breadcrumbs[0].Command)
	}
}

func TestSharePointUploadCommand(t *testing.T) {
	out := setupUpload(t, output.FormatHuman)
	storageDriveID, storageItemID = "drive-1", "folder-1"
	uploadSharePoint = func(_ *config.Config, account, team, site, drive string, opts storage.UploadOptions) (*storage.UploadInfo, error) {
		if team != "" || site != "" || drive != "drive-1" || opts.FolderID != "folder-1" {
			t.Errorf("upload args = %q %q %q %#v", team, site, drive, opts)
		}
		return uploadedFixture(), nil
	}
	if err := sharePointUploadCmd.RunE(sharePointUploadCmd, []string{"invoice.pdf"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Uploaded invoice.pdf", "3 bytes", "item: item-1", "drive: drive-1", "path: /Invoices/invoice.pdf", "url: https://example.test/i"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q: %s", want, out)
		}
	}

	failure := errors.New("boom")
	uploadSharePoint = func(*config.Config, string, string, string, string, storage.UploadOptions) (*storage.UploadInfo, error) {
		return nil, failure
	}
	if err := sharePointUploadCmd.RunE(sharePointUploadCmd, []string{"invoice.pdf"}); !errors.Is(err, failure) {
		t.Fatalf("error = %v", err)
	}
}

func TestUploadBreadcrumbs(t *testing.T) {
	crumbs := uploadBreadcrumbs(uploadedFixture(), "sharepoint")
	if crumbs[0].Command != "md365 sharepoint list --account talendos --drive-id drive-1 --item-id folder-1 --json" {
		t.Fatalf("breadcrumb = %q", crumbs[0].Command)
	}
	if len(crumbs) != 2 || crumbs[1].Command != "https://example.test/i" {
		t.Fatalf("breadcrumbs = %#v", crumbs)
	}
	crumbs = uploadBreadcrumbs(&storage.UploadInfo{ItemInfo: storage.ItemInfo{Account: "work"}}, "sharepoint")
	if len(crumbs) != 1 || crumbs[0].Command != "md365 sharepoint list --account work --drive-id <drive-id> --item-id <parent-folder-id> --json" {
		t.Fatalf("fallback breadcrumbs = %#v", crumbs)
	}
}

func TestUploadCommandValidation(t *testing.T) {
	tests := []struct {
		name    string
		command *cobra.Command
		setup   func()
	}{
		{"no account", oneDriveUploadCmd, func() { storageAccount = "" }},
		{"path and item", oneDriveUploadCmd, func() { storagePath, storageItemID = "A", "id" }},
		{"no library", sharePointUploadCmd, func() {}},
		{"two libraries", sharePointUploadCmd, func() { storageTeamID, storageDriveID = "t", "d" }},
		{"sharepoint path and item", sharePointUploadCmd, func() { storageSiteID, storagePath, storageItemID = "s", "A", "id" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setupUpload(t, output.FormatJSON)
			uploadOneDrive = func(*config.Config, string, storage.UploadOptions) (*storage.UploadInfo, error) {
				t.Fatal("upload must not run")
				return nil, nil
			}
			uploadSharePoint = func(*config.Config, string, string, string, string, storage.UploadOptions) (*storage.UploadInfo, error) {
				t.Fatal("upload must not run")
				return nil, nil
			}
			test.setup()
			if err := test.command.RunE(test.command, []string{"invoice.pdf"}); apierr.As(err).Code != apierr.CodeUsage {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestUploadDryRunPreview(t *testing.T) {
	file := filepath.Join(t.TempDir(), "invoice.pdf")
	if err := os.WriteFile(file, []byte("pdf"), 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(t.TempDir(), "large.bin")
	if err := os.WriteFile(large, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, 4*1024*1024+1); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, path, file string
		setup            func()
		method, resource string
		operations       int
	}{
		{"onedrive path", "onedrive upload", file, func() { storagePath = "A" }, "PUT", "/me/drive/root:/{path}:/content", 1},
		{"onedrive item", "onedrive upload", file, func() { storageItemID = "id" }, "PUT", "/me/drive/items/{folder-item-id}:/{name}:/content", 1},
		{"onedrive large item", "onedrive upload", large, func() { storageItemID = "id" }, "POST", "/me/drive/items/{folder-item-id}:/{name}:/createUploadSession", 2},
		{"drive", "sharepoint upload", file, func() { storageDriveID = "d" }, "PUT", "/drives/{drive-id}/root:/{path}:/content", 1},
		{"team", "sharepoint upload", file, func() { storageTeamID = "t" }, "PUT", "/groups/{team-id}/drive/root:/{path}:/content", 1},
		{"site large", "sharepoint upload", large, func() { storageSiteID = "s" }, "POST", "/sites/{site-id}/drive/root:/{path}:/createUploadSession", 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setupUpload(t, output.FormatJSON)
			test.setup()
			policy, _ := commandmeta.Lookup(test.path)
			preview, err := buildDryRunPreview(test.path, []string{test.file}, policy)
			if err != nil {
				t.Fatal(err)
			}
			if preview.Account != "talendos" || preview.Operation != "upload_drive_item" || len(preview.Operations) != test.operations {
				t.Fatalf("preview = %#v", preview)
			}
			op := preview.Operations[0]
			if op.Method != test.method || op.Resource != test.resource {
				t.Fatalf("operation = %s %s", op.Method, op.Resource)
			}
		})
	}

	t.Run("invalid inputs", func(t *testing.T) {
		setupUpload(t, output.FormatJSON)
		policy, _ := commandmeta.Lookup("onedrive upload")
		storageRemoteName = "a/b.pdf"
		if _, err := buildDryRunPreview("onedrive upload", []string{file}, policy); apierr.As(err).Code != apierr.CodeUsage {
			t.Fatalf("invalid name = %v", err)
		}
		storageRemoteName = ""
		if _, err := buildDryRunPreview("onedrive upload", nil, policy); apierr.As(err).Code != apierr.CodeUsage {
			t.Fatalf("missing file = %v", err)
		}
		storageAccount = "unknown"
		if _, err := buildDryRunPreview("onedrive upload", []string{file}, policy); err == nil {
			t.Fatal("expected unknown account error")
		}
	})
}
