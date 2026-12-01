package permissions

// supported: macOS protects these folders.
const supported = true

// Settings pages for fixing access by hand.
const (
	FilesAndFoldersURL = "x-apple.systempreferences:com.apple.preference.security?Privacy_FilesAndFolders"
	FullDiskAccessURL  = "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles"
)
