package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lcorneliussen/md365/internal/config"
	"github.com/lcorneliussen/md365/internal/graph"
)

// UploadInfo describes a file uploaded to OneDrive or SharePoint.
type UploadInfo struct {
	ItemInfo
	ConflictBehavior string `json:"conflict_behavior"`
	UploadMethod     string `json:"upload_method"`
	LocalPath        string `json:"local_path"`
	RemoteName       string `json:"remote_name"`
}

// UploadOptions controls a local-file upload into a Drive.
type UploadOptions struct {
	LocalPath  string
	FolderPath string
	FolderID   string
	RemoteName string
	Conflict   string
}

func UploadOneDrive(cfg *config.Config, account string, opts UploadOptions) (*UploadInfo, error) {
	prepared, err := prepareUpload(opts)
	if err != nil {
		return nil, err
	}
	defer prepared.file.Close()

	client, err := clientFor(cfg, account)
	if err != nil {
		return nil, err
	}
	item, err := client.UploadMyDriveFile(prepared.folderID, prepared.folderPath, prepared.remoteName, prepared.file, prepared.size, prepared.conflict)
	if err != nil {
		return nil, err
	}
	return newUploadInfo(account, prepared, item), nil
}

func UploadSharePoint(cfg *config.Config, account, teamID, siteID, driveID string, opts UploadOptions) (*UploadInfo, error) {
	selectors := 0
	for _, value := range []string{teamID, siteID, driveID} {
		if value != "" {
			selectors++
		}
	}
	if selectors != 1 {
		return nil, fmt.Errorf("choose exactly one of --team-id, --site-id, or --drive-id")
	}

	prepared, err := prepareUpload(opts)
	if err != nil {
		return nil, err
	}
	defer prepared.file.Close()

	client, err := clientFor(cfg, account)
	if err != nil {
		return nil, err
	}

	var item *graph.DriveItem
	switch {
	case driveID != "":
		item, err = client.UploadDriveFile(driveID, prepared.folderID, prepared.folderPath, prepared.remoteName, prepared.file, prepared.size, prepared.conflict)
	case teamID != "":
		item, err = client.UploadGroupDriveFile(teamID, prepared.folderID, prepared.folderPath, prepared.remoteName, prepared.file, prepared.size, prepared.conflict)
	default:
		item, err = client.UploadSiteDriveFile(siteID, prepared.folderID, prepared.folderPath, prepared.remoteName, prepared.file, prepared.size, prepared.conflict)
	}
	if err != nil {
		return nil, err
	}
	return newUploadInfo(account, prepared, item), nil
}

type preparedUpload struct {
	localPath  string
	folderPath string
	folderID   string
	remoteName string
	conflict   graph.ConflictBehavior
	file       *os.File
	size       int64
	method     string
}

func prepareUpload(opts UploadOptions) (*preparedUpload, error) {
	localPath := strings.TrimSpace(opts.LocalPath)
	if localPath == "" {
		return nil, fmt.Errorf("local file path is required")
	}
	if opts.FolderID != "" && strings.Trim(opts.FolderPath, "/") != "" {
		return nil, fmt.Errorf("--path and --item-id are mutually exclusive")
	}

	conflict, err := graph.NormalizeConflictBehavior(opts.Conflict)
	if err != nil {
		return nil, err
	}

	info, err := os.Stat(localPath)
	if err != nil {
		return nil, fmt.Errorf("local file: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("local path %q is a directory", localPath)
	}

	remoteName := strings.TrimSpace(opts.RemoteName)
	if remoteName == "" {
		remoteName = filepath.Base(localPath)
	}
	if remoteName == "." || remoteName == string(filepath.Separator) {
		return nil, fmt.Errorf("remote file name is required")
	}

	file, err := os.Open(localPath)
	if err != nil {
		return nil, fmt.Errorf("open local file: %w", err)
	}

	return &preparedUpload{
		localPath:  localPath,
		folderPath: strings.Trim(opts.FolderPath, "/"),
		folderID:   strings.TrimSpace(opts.FolderID),
		remoteName: remoteName,
		conflict:   conflict,
		file:       file,
		size:       info.Size(),
		method:     graph.UploadMethodForSize(info.Size()),
	}, nil
}

func newUploadInfo(account string, prepared *preparedUpload, item *graph.DriveItem) *UploadInfo {
	info := convertItem(account, *item)
	return &UploadInfo{
		ItemInfo:         info,
		ConflictBehavior: string(prepared.conflict),
		UploadMethod:     prepared.method,
		LocalPath:        prepared.localPath,
		RemoteName:       prepared.remoteName,
	}
}

// PlanUpload validates upload inputs without contacting Microsoft Graph.
func PlanUpload(opts UploadOptions) (map[string]any, error) {
	prepared, err := prepareUpload(opts)
	if err != nil {
		return nil, err
	}
	defer prepared.file.Close()

	destination := prepared.remoteName
	if prepared.folderID != "" {
		destination = prepared.folderID + "/" + prepared.remoteName
	} else if prepared.folderPath != "" {
		destination = prepared.folderPath + "/" + prepared.remoteName
	}

	return map[string]any{
		"local_path":        prepared.localPath,
		"remote_name":       prepared.remoteName,
		"destination":       destination,
		"folder_path":       prepared.folderPath,
		"folder_item_id":    prepared.folderID,
		"size_bytes":        prepared.size,
		"conflict_behavior": string(prepared.conflict),
		"upload_method":     prepared.method,
	}, nil
}
