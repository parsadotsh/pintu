package app

import (
	"os"
	"path/filepath"
	"sync"
)

// Pintu was called Session Gate at first. An installation from then keeps
// its data folder, file names and keychain items; a new one gets Pintu's.
const (
	dirName, legacyDirName   = "Pintu", "session-gate"
	dbName, legacyDBName     = "pintu.db", "session-gate.db"
	logName, legacyLogName   = "pintu.log", "session-gate.log"
	keychainName, legacyName = "Pintu", "session-gate"
)

// DefaultDataDir is where Pintu keeps its files. It is settled once per
// run: erasing Pintu mustn't change the answer halfway.
var DefaultDataDir = sync.OnceValue(func() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return defaultDataDir(d)
})

func defaultDataDir(configDir string) string {
	if old := filepath.Join(configDir, legacyDirName); isLegacy(old) {
		return old
	}
	return filepath.Join(configDir, dirName)
}

// isLegacy reports whether dataDir holds a database from before the rename.
func isLegacy(dataDir string) bool {
	_, err := os.Stat(filepath.Join(dataDir, legacyDBName))
	return err == nil
}

func dbPath(dataDir string) string {
	if isLegacy(dataDir) {
		return filepath.Join(dataDir, legacyDBName)
	}
	return filepath.Join(dataDir, dbName)
}

// logPath is the log file of the Pintu with this data folder.
func logPath(dataDir string) string {
	if isLegacy(dataDir) {
		return filepath.Join(dataDir, legacyLogName)
	}
	return filepath.Join(dataDir, logName)
}

func keychainService(dataDir string) string {
	if isLegacy(dataDir) {
		return legacyName
	}
	return keychainName
}
