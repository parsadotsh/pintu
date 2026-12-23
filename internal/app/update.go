package app

import (
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/parsadotsh/pintu/internal/store"
	"github.com/parsadotsh/pintu/internal/update"
)

const (
	settingUpdate      = "update"
	settingLastVersion = "last_version"
)

type updateStore struct{ db *store.DB }

func (u updateStore) LoadUpdate() (update.Saved, error) {
	var s update.Saved
	err := u.db.Get(store.KindSetting, settingUpdate, &s)
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return s, err
}

func (u updateStore) SaveUpdate(s update.Saved) error {
	return u.db.Put(store.KindSetting, settingUpdate, s)
}

// newUpdater prepares updates; they start once the desktop app exists.
func (a *App) newUpdater(desktop bool) *update.Manager {
	return update.New(update.Options{
		Version: a.opts.Version,
		// Only the installed Pintu updates itself, not one running on
		// another data folder: it would come back without its flags.
		Desktop:  desktop && a.instanceSuffix() == "" || harnessUpdates,
		CacheDir: filepath.Join(a.opts.DataDir, "sigstore"),
		Store:    updateStore{a.db}, Logger: a.logger, OnChange: a.updateTray,
		Restarting: func(yes bool) { a.shell.AboutToRestart(yes) },
	})
}

// noteVersion notices that this is another version of Pintu than last time.
//
// macOS remembers privacy permissions for an app that isn't signed by a
// known developer by its exact code. After an update the old entries stay in
// System Settings, switched on, but no longer count, and Screen Recording
// can't be asked for again while its entry is there. So Pintu clears its own
// entries, and asks again from a clean slate.
func (a *App) noteVersion() {
	var last string
	err := a.db.Get(store.KindSetting, settingLastVersion, &last)
	if last == a.opts.Version {
		return
	}
	if err := a.db.Put(store.KindSetting, settingLastVersion, a.opts.Version); err != nil {
		a.logger.Warn("saving the version", "err", err)
		return
	}
	if a.instanceSuffix() == "" {
		noteInstalled(a.opts.Version)
	}
	id := bundleID()
	if runtime.GOOS != "darwin" || id == "" || a.instanceSuffix() != "" && !harnessUpdates || !adHocSigned() {
		return
	}
	asked, aerr := folderStore{a.db}.LoadAsked()
	if errors.Is(err, store.ErrNotFound) && len(asked) == 0 || aerr != nil {
		return // a new installation: nothing to forget
	}
	if out, err := exec.Command("/usr/bin/tccutil", "reset", "All", id).CombinedOutput(); err != nil {
		a.logger.Warn("clearing old macOS permissions", "err", err, "out", string(out))
	}
	if err := a.db.Delete(store.KindSetting, settingFoldersAsked); err != nil && !errors.Is(err, store.ErrNotFound) {
		a.logger.Warn("clearing which folders were asked for", "err", err)
	}
	a.logger.Info("a new version: macOS permissions have to be allowed again", "was", last)
	a.permissionsForgotten = true
}
