package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlanUploadDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "invoice.pdf")
	if err := os.WriteFile(path, []byte("pdf-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanUpload(UploadOptions{LocalPath: path, FolderPath: "Verwaltung/Buchhaltung/AR 2026"})
	if err != nil {
		t.Fatal(err)
	}
	if plan["remote_name"] != "invoice.pdf" {
		t.Fatalf("remote_name = %#v", plan["remote_name"])
	}
	if plan["destination"] != "Verwaltung/Buchhaltung/AR 2026/invoice.pdf" {
		t.Fatalf("destination = %#v", plan["destination"])
	}
	if plan["conflict_behavior"] != "fail" {
		t.Fatalf("conflict = %#v", plan["conflict_behavior"])
	}
	if plan["upload_method"] != "simple" {
		t.Fatalf("method = %#v", plan["upload_method"])
	}
	if plan["size_bytes"] != int64(9) {
		t.Fatalf("size = %#v", plan["size_bytes"])
	}
}

func TestPlanUploadRejectsDirectoryAndConflicts(t *testing.T) {
	dir := t.TempDir()
	if _, err := PlanUpload(UploadOptions{LocalPath: dir}); err == nil {
		t.Fatal("expected directory error")
	}
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanUpload(UploadOptions{LocalPath: path, FolderPath: "A", FolderID: "id-1"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("error = %v", err)
	}
	if _, err := PlanUpload(UploadOptions{LocalPath: path, Conflict: "upsert"}); err == nil {
		t.Fatal("expected conflict validation error")
	}
}

func TestPrepareUploadUsesRemoteNameOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "local.bin")
	if err := os.WriteFile(path, []byte("1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	prepared, err := prepareUpload(UploadOptions{LocalPath: path, RemoteName: "remote.bin", Conflict: "replace"})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.file.Close()
	if prepared.remoteName != "remote.bin" || prepared.conflict != "replace" {
		t.Fatalf("prepared = %#v", prepared)
	}
}
