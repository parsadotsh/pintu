//go:build !darwin

package permissions

// supported: only macOS protects folders this way.
const supported = false

const (
	FilesAndFoldersURL = ""
	FullDiskAccessURL  = ""
)
