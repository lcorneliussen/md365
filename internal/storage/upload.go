package storage

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/lcorneliussen/md365/internal/apierr"
	"github.com/lcorneliussen/md365/internal/config"
	"github.com/lcorneliussen/md365/internal/graph"
)

var uploadClientFor = clientFor

// UploadInfo describes a file uploaded to OneDrive or SharePoint.
type UploadInfo struct {
	ItemInfo
	ParentID         string `json:"parent_id,omitempty"`
	Path             string `json:"path,omitempty" untrusted:"onedrive_sharepoint,drive_item"`
	ConflictBehavior string `json:"conflict_behavior"`
	UploadMethod     string `json:"upload_method"`
	LocalPath        string `json:"local_path"`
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

	client, err := uploadClientFor(cfg, account)
	if err != nil {
		return nil, err
	}
	item, err := client.UploadMyDriveFile(prepared.folderID, prepared.folderPath, prepared.remoteName, prepared.file, prepared.size, prepared.conflict)
	if err != nil {
		return nil, uploadError(err, account, "onedrive upload", "Files.ReadWrite", prepared.conflict)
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
		return nil, apierr.Usage("choose exactly one of --team-id, --site-id, or --drive-id")
	}

	prepared, err := prepareUpload(opts)
	if err != nil {
		return nil, err
	}
	defer prepared.file.Close()

	client, err := uploadClientFor(cfg, account)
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
		return nil, uploadError(err, account, "sharepoint upload", "Files.ReadWrite.All", prepared.conflict)
	}
	info := newUploadInfo(account, prepared, item)
	if info.DriveID == "" {
		info.DriveID = driveID
	}
	return info, nil
}

func uploadError(err error, account, command, scope string, conflict graph.ConflictBehavior) error {
	var graphErr *apierr.Error
	if !errors.As(err, &graphErr) || graphErr.Hint != "" {
		return err
	}
	switch graphErr.Code {
	case apierr.CodeConflict:
		if conflict == graph.ConflictFail {
			graphErr.Hint = "Use --conflict replace to overwrite the existing file or --conflict rename to keep both"
		}
	case apierr.CodeForbidden:
		graphErr.Hint = fmt.Sprintf("Uploads need %s. Grant it with: md365 auth login --account %s --command %q", scope, account, command)
	}
	return err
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
	localPath := opts.LocalPath
	if strings.TrimSpace(localPath) == "" {
		return nil, apierr.Usage("local file path is required")
	}
	folderID := strings.TrimSpace(opts.FolderID)
	if opts.FolderID != "" && opts.FolderPath != "" {
		return nil, apierr.Usage("--path and --item-id are mutually exclusive")
	}
	folderPath, err := graph.NormalizeUploadFolderPath(opts.FolderPath)
	if err != nil {
		return nil, apierr.Usage(err.Error())
	}
	conflict, err := graph.NormalizeConflictBehavior(opts.Conflict)
	if err != nil {
		return nil, apierr.Usage(err.Error())
	}

	info, err := os.Stat(localPath)
	if err != nil {
		return nil, localFileError(localPath, err)
	}
	if err := checkUploadable(localPath, info); err != nil {
		return nil, err
	}

	remoteName := opts.RemoteName
	if remoteName == "" {
		remoteName = filepath.Base(localPath)
	}
	if err := graph.ValidateUploadFileName(remoteName); err != nil {
		return nil, apierr.Usage(err.Error())
	}

	file, err := os.Open(localPath)
	if err != nil {
		return nil, localFileError(localPath, err)
	}
	info, err = file.Stat()
	if err == nil {
		err = checkUploadable(localPath, info)
	}
	if err != nil {
		file.Close()
		return nil, err
	}

	return &preparedUpload{
		localPath:  localPath,
		folderPath: folderPath,
		folderID:   folderID,
		remoteName: remoteName,
		conflict:   conflict,
		file:       file,
		size:       info.Size(),
		method:     graph.UploadMethodForSize(info.Size()),
	}, nil
}

func localFileError(localPath string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return &apierr.Error{Code: apierr.CodeNotFound, Message: fmt.Sprintf("local file %q not found", localPath), Cause: err}
	}
	return fmt.Errorf("local file: %w", err)
}

func checkUploadable(localPath string, info fs.FileInfo) error {
	if info.IsDir() {
		return apierr.Usage(fmt.Sprintf("local path %q is a directory", localPath))
	}
	if !info.Mode().IsRegular() {
		return apierr.Usage(fmt.Sprintf("local path %q is not a regular file", localPath))
	}
	return nil
}

func newUploadInfo(account string, prepared *preparedUpload, item *graph.DriveItem) *UploadInfo {
	info := &UploadInfo{
		ItemInfo:         convertItem(account, *item),
		ParentID:         prepared.folderID,
		ConflictBehavior: string(prepared.conflict),
		UploadMethod:     prepared.method,
		LocalPath:        prepared.localPath,
	}
	if item.ParentReference != nil && item.ParentReference.ID != "" {
		info.ParentID = item.ParentReference.ID
	}
	info.Path = uploadedPath(info.ParentPath, info.Name, prepared)
	return info
}

// uploadedPath returns the uploaded file's path from the drive root.
func uploadedPath(parentPath, name string, prepared *preparedUpload) string {
	folder := prepared.folderPath
	if _, rest, ok := strings.Cut(parentPath, "root:"); ok {
		folder = strings.Trim(rest, "/")
		if decoded, err := url.PathUnescape(folder); err == nil {
			folder = decoded
		}
	} else if prepared.folderID != "" {
		return ""
	}
	if folder == "" {
		return "/" + name
	}
	return "/" + folder + "/" + name
}

// PlanUpload validates upload inputs without contacting Microsoft Graph.
func PlanUpload(opts UploadOptions) (map[string]any, error) {
	prepared, err := prepareUpload(opts)
	if err != nil {
		return nil, err
	}
	defer prepared.file.Close()

	plan := map[string]any{
		"local_path":        prepared.localPath,
		"remote_name":       prepared.remoteName,
		"size_bytes":        prepared.size,
		"conflict_behavior": string(prepared.conflict),
		"upload_method":     prepared.method,
	}
	if prepared.folderID != "" {
		plan["folder_item_id"] = prepared.folderID
	} else {
		plan["folder_path"] = prepared.folderPath
		plan["destination"] = uploadedPath("", prepared.remoteName, prepared)
	}
	return plan, nil
}
