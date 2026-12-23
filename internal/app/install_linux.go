//go:build linux

package app

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/parsadotsh/pintu/internal/desktop"
	"github.com/parsadotsh/pintu/internal/icon"
)

// Install puts this program where Linux desktops look for a user's own apps:
// ~/.local/bin, with an entry and an icon for the app menu. Nothing needs
// root, so Pintu can update itself there.
func Install() error {
	p, err := installPaths()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	if exe != p.bin {
		in, err := os.Open(exe)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := place(p.bin, in, 0o755); err != nil {
			return err
		}
	}
	if err := place(p.icon, strings.NewReader(string(icon.AppPNG(256))), 0o644); err != nil {
		return err
	}
	entry := "[Desktop Entry]\nType=Application\nName=Pintu\nComment=Let Claude use this computer, only when you unlock it\n" +
		"Exec=" + desktopQuote(p.bin) + "\nIcon=" + BundleID + "\nCategories=Utility;\nTerminal=false\n"
	if err := place(p.entry, strings.NewReader(entry), 0o644); err != nil {
		return err
	}
	fmt.Println("Pintu is installed in", p.bin)
	if m := desktop.Missing(); m != "" {
		fmt.Printf("\nIts window needs %s, which this system doesn't have yet:\n\n", m)
		fmt.Println("  Debian, Ubuntu   sudo apt install libgtk-4-1 libwebkitgtk-6.0-4")
		fmt.Println("  Fedora           sudo dnf install gtk4 webkitgtk6.0")
		fmt.Println("  Arch             sudo pacman -S gtk4 webkitgtk-6.0")
		fmt.Println("\nWithout it, Pintu prints a link to its page instead.")
	}
	fmt.Println("\nOpen it from your apps, or run", p.bin)
	return nil
}

// Uninstall removes what Install made. Pintu's settings stay ("pintu reset"
// erases them).
func Uninstall() error {
	p, err := installPaths()
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range []string{p.entry, p.icon, p.autostart, p.bin + ".bak", p.bin} {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if len(errs) == 0 {
		fmt.Println("Pintu is uninstalled. Its settings are still in", DefaultDataDir())
	}
	return errors.Join(errs...)
}

type paths struct{ bin, icon, entry, autostart string }

func installPaths() (paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return paths{}, err
	}
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		data = filepath.Join(home, ".local", "share")
	}
	conf, err := os.UserConfigDir()
	if err != nil {
		return paths{}, err
	}
	return paths{
		bin:       filepath.Join(home, ".local", "bin", "pintu"),
		icon:      filepath.Join(data, "icons", "hicolor", "256x256", "apps", BundleID+".png"),
		entry:     filepath.Join(data, "applications", BundleID+".desktop"),
		autostart: filepath.Join(conf, "autostart", BundleID+".desktop"),
	}, nil
}

// place writes a file whole or not at all, also over a program that's running.
func place(path string, from io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".pintu-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, from)
	if err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// desktopQuote quotes a path for a desktop entry's Exec line.
func desktopQuote(s string) string {
	s = strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`, `%`, `%%`).Replace(s)
	return `"` + s + `"`
}
