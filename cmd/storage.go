package cmd

import (
	"fmt"
	"strings"

	"github.com/lcorneliussen/md365/internal/output"
	"github.com/lcorneliussen/md365/internal/storage"
	"github.com/spf13/cobra"
)

var (
	storageAccount    string
	storagePath       string
	storageItemID     string
	storageTeamID     string
	storageSiteID     string
	storageDriveID    string
	storageLimit      int
	filesSearchLimit  int
	storageConflict   string
	storageRemoteName string

	uploadOneDrive   = storage.UploadOneDrive
	uploadSharePoint = storage.UploadSharePoint
)

var filesCmd = &cobra.Command{
	Use:   "files",
	Short: "Search files across Microsoft 365",
	Long:  "Search OneDrive and SharePoint content visible to the signed-in account.",
}

var filesSearchCmd = &cobra.Command{
	Use:   "search QUERY",
	Short: "Search OneDrive and SharePoint files",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if storageAccount == "" {
			return usageError("--account is required")
		}
		query := strings.TrimSpace(args[0])
		if query == "" {
			return usageError("search query must not be empty")
		}
		requestLimit, err := lookaheadLimit(filesSearchLimit)
		if err != nil {
			return err
		}
		values, err := storage.Search(cfg, storageAccount, query, requestLimit)
		if err != nil {
			return err
		}
		values, page := collectionPage(values, filesSearchLimit)
		if writer.IsHuman() {
			printSearchResults(cmd, values)
			return nil
		}
		return writeOK(values,
			output.WithSummary(fmt.Sprintf("%d files and folders", len(values))),
			output.WithMeta("source", "graph_search"),
			output.WithMeta("query", query),
			output.WithBreadcrumbs(output.Breadcrumb{
				Action:      "browse_library",
				Command:     "md365 sharepoint list --account <name> --drive-id <drive-id> --item-id <folder-item-id>",
				Description: "Browse a matched folder by stable drive and item IDs",
			}),
			page,
		)
	},
}

var oneDriveCmd = &cobra.Command{
	Use:   "onedrive",
	Short: "OneDrive commands",
	Long:  "Browse and upload files in the signed-in user's OneDrive.",
}

var oneDriveListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List OneDrive files and folders",
	RunE: func(cmd *cobra.Command, args []string) error {
		if storageAccount == "" {
			return usageError("--account is required")
		}
		if storagePath != "" && storageItemID != "" {
			return usageError("--path and --item-id are mutually exclusive")
		}
		requestLimit, err := lookaheadLimit(storageLimit)
		if err != nil {
			return err
		}
		values, err := storage.ListOneDrive(cfg, storageAccount, storageItemID, storagePath, requestLimit)
		if err != nil {
			return err
		}
		values, page := collectionPage(values, storageLimit)
		return writeStorageItems(cmd, values, "onedrive", page)
	},
}

var oneDriveUploadCmd = &cobra.Command{
	Use:   "upload LOCAL_FILE",
	Short: "Upload a local file to OneDrive",
	Long: `Upload a local file into the signed-in user's OneDrive.

Destination folder defaults to the drive root. Use --path for a folder path
from the drive root, or --item-id for a stable folder item ID. Files larger
than 4 MiB use a Microsoft Graph upload session automatically.

Conflict handling defaults to fail. Use --conflict replace or rename to
overwrite or keep both files when the remote name already exists.
Requires the Files.ReadWrite delegated permission.`,
	Args: uploadArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts, err := uploadOptions(args[0], false)
		if err != nil {
			return err
		}
		uploaded, err := uploadOneDrive(cfg, storageAccount, opts)
		if err != nil {
			return err
		}
		return writeUploadResult(cmd, uploaded, "onedrive")
	},
}

var sharePointCmd = &cobra.Command{
	Use:   "sharepoint",
	Short: "SharePoint document library commands",
	Long:  "Discover, browse, and upload to SharePoint document libraries for a site or Microsoft Teams team.",
}

var sharePointLibrariesCmd = &cobra.Command{
	Use:     "libraries",
	Aliases: []string{"drives"},
	Short:   "List SharePoint document libraries",
	RunE: func(cmd *cobra.Command, args []string) error {
		if storageAccount == "" {
			return usageError("--account is required")
		}
		if (storageTeamID == "") == (storageSiteID == "") {
			return usageError("choose exactly one of --team-id or --site-id")
		}
		requestLimit, err := lookaheadLimit(storageLimit)
		if err != nil {
			return err
		}
		var values []storage.LibraryInfo
		if storageTeamID != "" {
			values, err = storage.ListTeamLibraries(cfg, storageAccount, storageTeamID, requestLimit)
		} else {
			values, err = storage.ListSiteLibraries(cfg, storageAccount, storageSiteID, requestLimit)
		}
		if err != nil {
			return err
		}
		values, page := collectionPage(values, storageLimit)
		if writer.IsHuman() {
			printLibraries(cmd, values)
			return nil
		}
		return writeOK(values,
			output.WithSummary(fmt.Sprintf("%d document libraries", len(values))),
			output.WithMeta("source", "graph"),
			output.WithBreadcrumbs(output.Breadcrumb{
				Action:      "browse_library",
				Command:     "md365 sharepoint list --account <name> --drive-id <drive-id>",
				Description: "Browse a document library by its returned drive ID",
			}),
			page,
		)
	},
}

var sharePointListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List SharePoint files and folders",
	RunE: func(cmd *cobra.Command, args []string) error {
		if storageAccount == "" {
			return usageError("--account is required")
		}
		selectors := 0
		for _, value := range []string{storageTeamID, storageSiteID, storageDriveID} {
			if value != "" {
				selectors++
			}
		}
		if selectors != 1 {
			return usageError("choose exactly one of --team-id, --site-id, or --drive-id")
		}
		if storagePath != "" && storageItemID != "" {
			return usageError("--path and --item-id are mutually exclusive")
		}
		requestLimit, err := lookaheadLimit(storageLimit)
		if err != nil {
			return err
		}
		var values []storage.ItemInfo
		if storageDriveID != "" {
			values, err = storage.ListDrive(cfg, storageAccount, storageDriveID, storageItemID, storagePath, requestLimit)
		} else if storageTeamID != "" {
			values, err = storage.ListTeamDrive(cfg, storageAccount, storageTeamID, storageItemID, storagePath, requestLimit)
		} else {
			values, err = storage.ListSiteDrive(cfg, storageAccount, storageSiteID, storageItemID, storagePath, requestLimit)
		}
		if err != nil {
			return err
		}
		values, page := collectionPage(values, storageLimit)
		return writeStorageItems(cmd, values, "sharepoint", page)
	},
}

var sharePointUploadCmd = &cobra.Command{
	Use:   "upload LOCAL_FILE",
	Short: "Upload a local file to a SharePoint document library",
	Long: `Upload a local file into a SharePoint document library.

Choose exactly one library selector: --team-id or --site-id for the default
library, or --drive-id for a specific library returned by
"sharepoint libraries". Destination folder defaults to the library root.
Use --path for a folder path from the library root, such as
"TalendosGmbH/Verwaltung/Buchhaltung/AR 2026", or --item-id for a
stable folder item ID.

Files larger than 4 MiB use a Microsoft Graph upload session automatically.
Conflict handling defaults to fail. Use --conflict replace or rename to
overwrite or keep both files when the remote name already exists.
Requires the Files.ReadWrite.All delegated permission.`,
	Args: uploadArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts, err := uploadOptions(args[0], true)
		if err != nil {
			return err
		}
		uploaded, err := uploadSharePoint(cfg, storageAccount, storageTeamID, storageSiteID, storageDriveID, opts)
		if err != nil {
			return err
		}
		return writeUploadResult(cmd, uploaded, "sharepoint")
	},
}

func uploadArgs(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return usageError("upload requires exactly one LOCAL_FILE argument")
	}
	return nil
}

func uploadOptions(localPath string, sharePoint bool) (storage.UploadOptions, error) {
	if storageAccount == "" {
		return storage.UploadOptions{}, usageError("--account is required")
	}
	if sharePoint {
		selectors := 0
		for _, value := range []string{storageTeamID, storageSiteID, storageDriveID} {
			if value != "" {
				selectors++
			}
		}
		if selectors != 1 {
			return storage.UploadOptions{}, usageError("choose exactly one of --team-id, --site-id, or --drive-id")
		}
	}
	if storagePath != "" && storageItemID != "" {
		return storage.UploadOptions{}, usageError("--path and --item-id are mutually exclusive")
	}
	return storage.UploadOptions{
		LocalPath:  localPath,
		FolderPath: storagePath,
		FolderID:   storageItemID,
		RemoteName: storageRemoteName,
		Conflict:   storageConflict,
	}, nil
}

func printSearchResults(cmd *cobra.Command, values []storage.SearchResultInfo) {
	for _, value := range values {
		fmt.Fprintf(cmd.OutOrStdout(), "%d. %s  [%s]\n  item: %s", value.Rank, value.Name, value.Type, value.ID)
		if value.DriveID != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "  drive: %s", value.DriveID)
		}
		if value.ParentPath != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "\n  path: %s", value.ParentPath)
		}
		fmt.Fprintln(cmd.OutOrStdout())
	}
	if len(values) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No files or folders found")
	}
}

func printLibraries(cmd *cobra.Command, values []storage.LibraryInfo) {
	for _, value := range values {
		fmt.Fprintf(cmd.OutOrStdout(), "%s  [%s]\n  drive: %s\n", value.Name, value.DriveType, value.ID)
	}
	if len(values) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No document libraries found")
	}
}

func addStorageListFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&storageAccount, "account", "", "Account (required)")
	cmd.Flags().StringVar(&storagePath, "path", "", "Folder path from drive root")
	cmd.Flags().StringVar(&storageItemID, "item-id", "", "Folder item ID")
	cmd.Flags().IntVar(&storageLimit, "limit", 100, "Maximum files and folders")
}

func addStorageUploadFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&storageAccount, "account", "", "Account (required)")
	cmd.Flags().StringVar(&storagePath, "path", "", "Destination folder path from drive root")
	cmd.Flags().StringVar(&storageItemID, "item-id", "", "Destination folder item ID")
	cmd.Flags().StringVar(&storageRemoteName, "name", "", "Remote file name (defaults to the local basename)")
	cmd.Flags().StringVar(&storageConflict, "conflict", "fail", "Name conflict behavior: fail, replace, or rename")
}

func writeUploadResult(cmd *cobra.Command, uploaded *storage.UploadInfo, source string) error {
	if writer.IsHuman() {
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Uploaded %s  [%s, %d bytes]\n", uploaded.Name, uploaded.Type, uploaded.Size)
		fmt.Fprintf(out, "  item: %s", uploaded.ID)
		if uploaded.DriveID != "" {
			fmt.Fprintf(out, "  drive: %s", uploaded.DriveID)
		}
		fmt.Fprintln(out)
		if uploaded.Path != "" {
			fmt.Fprintf(out, "  path: %s\n", uploaded.Path)
		}
		if uploaded.WebURL != "" {
			fmt.Fprintf(out, "  url: %s\n", uploaded.WebURL)
		}
		fmt.Fprintf(out, "  method: %s  conflict: %s\n", uploaded.UploadMethod, uploaded.ConflictBehavior)
		return nil
	}
	return writeOK(uploaded,
		output.WithSummary(fmt.Sprintf("uploaded 1 file (%d bytes)", uploaded.Size)),
		output.WithMeta("source", "graph"),
		output.WithMeta("storage", source),
		output.WithMeta("upload_method", uploaded.UploadMethod),
		output.WithBreadcrumbs(uploadBreadcrumbs(uploaded, source)...),
	)
}

func uploadBreadcrumbs(uploaded *storage.UploadInfo, source string) []output.Breadcrumb {
	orPlaceholder := func(value, placeholder string) string {
		if value == "" {
			return placeholder
		}
		return value
	}
	command := fmt.Sprintf("md365 %s list --account %s", source, uploaded.Account)
	if source == "sharepoint" {
		command += " --drive-id " + orPlaceholder(uploaded.DriveID, "<drive-id>")
	}
	command += " --item-id " + orPlaceholder(uploaded.ParentID, "<parent-folder-id>") + " --json"
	breadcrumbs := []output.Breadcrumb{{
		Action:      "browse_folder",
		Command:     command,
		Description: "List the destination folder after upload",
	}}
	if uploaded.WebURL != "" {
		breadcrumbs = append(breadcrumbs, output.Breadcrumb{
			Action:      "open_in_browser",
			Command:     uploaded.WebURL,
			Description: "Open the uploaded file in Microsoft 365",
		})
	}
	return breadcrumbs
}

func writeStorageItems(cmd *cobra.Command, values []storage.ItemInfo, source string, options ...output.ResponseOption) error {
	if writer.IsHuman() {
		printStorageItems(cmd, values)
		return nil
	}
	base := []output.ResponseOption{
		output.WithSummary(fmt.Sprintf("%d files and folders", len(values))),
		output.WithMeta("source", "graph"),
		output.WithMeta("storage", source),
	}
	return writeOK(values, append(base, options...)...)
}

func printStorageItems(cmd *cobra.Command, values []storage.ItemInfo) {
	for _, value := range values {
		detail := value.Type
		if value.Type == "file" && value.Size > 0 {
			detail = fmt.Sprintf("%s, %d bytes", detail, value.Size)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s  [%s]\n  item: %s", value.Name, detail, value.ID)
		if value.DriveID != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "  drive: %s", value.DriveID)
		}
		fmt.Fprintln(cmd.OutOrStdout())
	}
	if len(values) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No files or folders found")
	}
}

func init() {
	filesSearchCmd.Flags().StringVar(&storageAccount, "account", "", "Account (required)")
	filesSearchCmd.Flags().IntVar(&filesSearchLimit, "limit", 25, "Maximum search results")
	filesCmd.AddCommand(filesSearchCmd)

	addStorageListFlags(oneDriveListCmd)
	addStorageUploadFlags(oneDriveUploadCmd)
	oneDriveCmd.AddCommand(oneDriveListCmd, oneDriveUploadCmd)

	addStorageListFlags(sharePointListCmd)
	sharePointListCmd.Flags().StringVar(&storageTeamID, "team-id", "", "Microsoft Teams team/group ID")
	sharePointListCmd.Flags().StringVar(&storageSiteID, "site-id", "", "SharePoint site ID")
	sharePointListCmd.Flags().StringVar(&storageDriveID, "drive-id", "", "SharePoint document library drive ID")

	addStorageUploadFlags(sharePointUploadCmd)
	sharePointUploadCmd.Flags().StringVar(&storageTeamID, "team-id", "", "Microsoft Teams team/group ID")
	sharePointUploadCmd.Flags().StringVar(&storageSiteID, "site-id", "", "SharePoint site ID")
	sharePointUploadCmd.Flags().StringVar(&storageDriveID, "drive-id", "", "SharePoint document library drive ID")

	sharePointLibrariesCmd.Flags().StringVar(&storageAccount, "account", "", "Account (required)")
	sharePointLibrariesCmd.Flags().StringVar(&storageTeamID, "team-id", "", "Microsoft Teams team/group ID")
	sharePointLibrariesCmd.Flags().StringVar(&storageSiteID, "site-id", "", "SharePoint site ID")
	sharePointLibrariesCmd.Flags().IntVar(&storageLimit, "limit", 100, "Maximum document libraries")
	sharePointCmd.AddCommand(sharePointListCmd, sharePointLibrariesCmd, sharePointUploadCmd)
}
