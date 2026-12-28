package cmd

import (
	"strings"
	"testing"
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
	if !strings.Contains(oneDriveUploadCmd.Use, "LOCAL_FILE") {
		t.Fatalf("onedrive upload use = %q", oneDriveUploadCmd.Use)
	}
	if !strings.Contains(sharePointUploadCmd.Use, "LOCAL_FILE") {
		t.Fatalf("sharepoint upload use = %q", sharePointUploadCmd.Use)
	}
	conflict := sharePointUploadCmd.Flags().Lookup("conflict")
	if conflict == nil || conflict.DefValue != "fail" {
		t.Fatalf("sharepoint upload --conflict default = %#v", conflict)
	}
	if oneDriveUploadCmd.Flags().Lookup("name") == nil {
		t.Fatal("onedrive upload missing --name")
	}
}
