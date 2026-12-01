package app

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/parsadotsh/session-gate/internal/store"
)

// BundleID is Pintu's macOS bundle identifier (scripts/build.sh): the name
// macOS keeps its privacy permissions under.
const BundleID = "computer.pintu.app"

// ResetPermissions puts Pintu's macOS privacy permissions back to "never
// asked" (Files & Folders, Full Disk Access, Screen Recording, Accessibility
// and the rest: tccutil reset All), and forgets which folders Pintu has
// asked about, so the next run goes through the prompts like a first run.
// Pintu must not be running for that data folder.
func ResetPermissions(opts Options) error {
	if runtime.GOOS != "darwin" {
		return errors.New("only macOS has these permissions")
	}
	unlock, err := lockDataDir(opts.DataDir)
	if err != nil {
		return err
	}
	defer unlock()
	if out, err := exec.Command("/usr/bin/tccutil", "reset", "All", BundleID).CombinedOutput(); err != nil {
		return fmt.Errorf("tccutil: %v: %s", err, out)
	}
	fmt.Println("macOS permissions for", BundleID, "reset: Pintu will be asked again.")
	dbPath := filepath.Join(opts.DataDir, "session-gate.db")
	if !store.Exists(dbPath) {
		return nil
	}
	sec, err := SecretStore(opts)
	if err != nil {
		return err
	}
	keys, err := loadKeys(sec, true)
	if err != nil {
		return err
	}
	db, err := store.Open(dbPath, keys)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.Delete(store.KindSetting, settingFoldersAsked); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	fmt.Println("Pintu's record of which folders it asked for is cleared.")
	return nil
}
