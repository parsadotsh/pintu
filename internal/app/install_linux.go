//go:build linux

package app

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/parsadotsh/pintu/internal/desktop"
	"github.com/parsadotsh/pintu/internal/icon"
	"github.com/parsadotsh/pintu/internal/localauth"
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
	if err := place(p.icon, strings.NewReader(string(icon.DesktopPNG(256))), 0o644); err != nil {
		return err
	}
	entry := "[Desktop Entry]\nType=Application\nName=Pintu\nComment=Let Claude use this computer, only when you unlock it\n" +
		"Exec=" + desktopQuote(p.bin) + "\nIcon=" + BundleID + "\nCategories=Utility;\nTerminal=false\n"
	if err := place(p.entry, strings.NewReader(entry), 0o644); err != nil {
		return err
	}
	fmt.Println("Pintu is installed in", p.bin)
	if m := desktop.Missing(); m != "" {
		offerPackages(m)
	}
	fmt.Println("\nOpen it from your apps, or run", p.bin)
	return nil
}

// packages is the command that installs what Pintu's window needs, here.
func packages() []string {
	has := func(name string) bool { _, err := exec.LookPath(name); return err == nil }
	_, err := os.Stat("/run/ostree-booted")
	switch atomic := err == nil; {
	case atomic && has("rpm-ostree"): // Fedora Kinoite, Silverblue, …
		return []string{"rpm-ostree", "install", "gtk4", "webkitgtk6.0"}
	case has("dnf"):
		return []string{"sudo", "dnf", "install", "gtk4", "webkitgtk6.0"}
	case has("apt-get"):
		return []string{"sudo", "apt-get", "install", "libgtk-4-1", "libwebkitgtk-6.0-4"}
	case has("pacman"):
		return []string{"sudo", "pacman", "-S", "--needed", "gtk4", "webkitgtk-6.0"}
	case has("zypper"):
		return []string{"sudo", "zypper", "install", "libgtk-4-1", "libwebkitgtk-6_0-4"}
	}
	return nil
}

// offerPackages runs that command if the person at the terminal agrees. It
// asks the terminal itself: the installer comes in through a pipe.
func offerPackages(missing string) {
	fmt.Printf("\nIts window needs %s, which this system doesn't have yet.\n", missing)
	cmd := packages()
	if cmd == nil {
		fmt.Println("Install GTK 4 and WebKitGTK 6.0 with your package manager.")
		return
	}
	line := strings.Join(cmd, " ")
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		fmt.Printf("Install it with:\n\n  %s\n", line)
		return
	}
	defer tty.Close()
	fmt.Fprintf(tty, "\n  %s\n\nRun this now? [Y/n] ", line)
	answer, err := bufio.NewReader(tty).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	if err != nil || (answer != "" && answer != "y" && answer != "yes") {
		fmt.Println("Run it yourself before you open Pintu.")
		return
	}
	c := exec.Command(cmd[0], cmd[1:]...)
	c.Stdin, c.Stdout, c.Stderr = tty, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		fmt.Println("\nThat didn't work. Pintu's window won't open until it does.")
	} else if cmd[0] == "rpm-ostree" {
		fmt.Println("\nRestart the computer before you open Pintu.")
	}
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
		if _, err := os.Stat(localauth.PolicyPath); err == nil {
			fmt.Println("\nTo also remove the file that let it ask for your password:\n\n  sudo rm", localauth.PolicyPath)
		}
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
