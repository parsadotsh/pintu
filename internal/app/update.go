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
	settingSignature   = "signature"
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

// noteVersion notices that this is another Pintu than last time.
//
// macOS remembers privacy permissions for a signature. Every release is
// signed with the same certificate, so updating keeps them. But 0.1.0 was
// signed ad hoc, and a build of one's own is signed differently: after such a
// change the old entries stay in System Settings, switched on, but no longer
// count, and Screen Recording can't be asked for again while its entry is
// there. So Pintu clears its own entries, and asks again from a clean slate.
func (a *App) noteVersion() {
	version, verr := a.noteSetting(settingLastVersion, a.opts.Version)
	if verr == nil && version != a.opts.Version && a.instanceSuffix() == "" {
		noteInstalled(a.opts.Version)
	}
	id, now := bundleID(), signature()
	if runtime.GOOS != "darwin" || id == "" || now == "" || a.instanceSuffix() != "" && !harnessUpdates {
		return
	}
	was, err := a.noteSetting(settingSignature, now)
	if err != nil || was == now {
		return
	}
	if out, err := exec.Command("/usr/bin/tccutil", "reset", "All", id).CombinedOutput(); err != nil {
		a.logger.Warn("clearing old macOS permissions", "err", err, "out", string(out))
	}
	// (0.1.0 noted neither its signature nor its version.)
	asked, err := folderStore{a.db}.LoadAsked()
	if was == "" && version == "" && len(asked) == 0 && err == nil {
		return // a new installation: there was nothing to forget
	}
	if err := a.db.Delete(store.KindSetting, settingFoldersAsked); err != nil && !errors.Is(err, store.ErrNotFound) {
		a.logger.Warn("clearing which folders were asked for", "err", err)
	}
	a.logger.Info("signed differently: macOS permissions have to be allowed again", "was", was, "now", now)
	a.permissionsForgotten = true
}

// noteSetting saves a setting and returns what it was, "" if it wasn't set.
func (a *App) noteSetting(key, now string) (string, error) {
	var was string
	if err := a.db.Get(store.KindSetting, key, &was); err != nil && !errors.Is(err, store.ErrNotFound) {
		a.logger.Warn("reading what ran last", "what", key, "err", err)
		return "", err
	}
	if was == now {
		return was, nil
	}
	if err := a.db.Put(store.KindSetting, key, now); err != nil {
		a.logger.Warn("saving what runs now", "what", key, "err", err)
		return "", err
	}
	return was, nil
}
