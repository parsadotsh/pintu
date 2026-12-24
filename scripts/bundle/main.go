// Command bundle makes the parts of the downloads that must come out
// the same on every machine, so they don't depend on the system's tools:
//
//	go run ./scripts/bundle icns <Pintu.icns>          the app icon (from internal/icon)
//	go run ./scripts/bundle notices <file> [<os>]      licences of everything in the binary (macOS)
//	go run ./scripts/bundle clean-signature <binary>   zero the unused end of its code signatures
//	go run ./scripts/bundle requirement <cert> <out>   what macOS remembers a signed Pintu by
//	go run ./scripts/bundle same <zip> <zip>           whether two apps differ only in their signature
//	go run ./scripts/bundle ico <Pintu.ico>            the icon for Windows
//	go run ./scripts/bundle resources <exe> <version>  icon, version and manifest for a Windows program
//	go run ./scripts/bundle zip <Pintu.app> <out.zip>  sorted entries, one timestamp (SOURCE_DATE_EPOCH)
package main

import (
	"archive/zip"
	"bytes"
	"debug/macho"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/parsadotsh/pintu/internal/icon"
)

func main() {
	args := os.Args[1:]
	var err error
	switch {
	case len(args) == 2 && args[0] == "icns":
		err = os.WriteFile(args[1], icns(), 0o644)
	case len(args) == 2 && args[0] == "notices":
		err = notices(args[1], "darwin")
	case len(args) == 3 && args[0] == "notices":
		err = notices(args[1], args[2])
	case len(args) == 2 && args[0] == "ico":
		err = ico(args[1])
	case len(args) == 3 && args[0] == "resources":
		err = resources(args[1], args[2])
	case len(args) == 2 && args[0] == "clean-signature":
		err = cleanSignature(args[1])
	case len(args) == 3 && args[0] == "requirement":
		err = requirement(args[1], args[2])
	case len(args) == 3 && args[0] == "same":
		err = sameButSignature(args[1], args[2])
	case len(args) == 3 && args[0] == "zip":
		err = zipApp(args[1], args[2])
	default:
		err = errors.New("usage: bundle icns <out> | notices <out> [<os>] | ico <out> | resources <exe> <version> | clean-signature <binary> | requirement <cert> <out> | same <zip> <zip> | zip <app> <out>")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bundle:", err)
		os.Exit(1)
	}
}

// icns packs the icon's PNGs into Apple's icon container: a type, a length
// and the image, for each size.
func icns() []byte {
	var body bytes.Buffer
	for _, e := range []struct {
		kind string
		px   int
	}{
		{"icp4", 16}, {"ic11", 32}, {"icp5", 32}, {"ic12", 64}, {"ic07", 128},
		{"ic13", 256}, {"ic08", 256}, {"ic14", 512}, {"ic09", 512}, {"ic10", 1024},
	} {
		img := icon.MacPNG(e.px)
		body.WriteString(e.kind)
		binary.Write(&body, binary.BigEndian, uint32(len(img)+8))
		body.Write(img)
	}
	var out bytes.Buffer
	out.WriteString("icns")
	binary.Write(&out, binary.BigEndian, uint32(body.Len()+8))
	out.Write(body.Bytes())
	return out.Bytes()
}

var licenceFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)([.-].*)?$`)

// notices collects the licence files of Go, of every module compiled into
// the app for one system, and of the fonts and icons. A module without one is an
// error.
func notices(out, goos string) error {
	type module struct{ name, dir string }
	seen := map[module]bool{}
	for _, arch := range []string{"arm64", "amd64"} {
		cgo, tags := "0", ""
		switch goos {
		case "darwin":
			cgo = "1"
		case "linux":
			tags = "purego"
		}
		cmd := exec.Command("go", "list", "-deps", "-tags", tags, "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}\t{{.Dir}}{{end}}{{end}}", "./cmd/pintu")
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+arch, "CGO_ENABLED="+cgo)
		cmd.Stderr = os.Stderr
		b, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("go list: %w", err)
		}
		for line := range strings.Lines(string(b)) {
			if name, dir, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
				seen[module{name, dir}] = true
			}
		}
	}
	mods := []module{}
	for m := range seen {
		mods = append(mods, m)
	}
	slices.SortFunc(mods, func(a, b module) int { return strings.Compare(a.name, b.name) })

	var buf bytes.Buffer
	buf.WriteString("Pintu includes the software, fonts and icons below, under these licences.\nThe source of each Go module is at https://pkg.go.dev/<its name>.\n")
	add := func(name, path string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rule := strings.Repeat("=", 78)
		fmt.Fprintf(&buf, "\n%s\n%s (%s)\n%s\n\n%s\n", rule, name, filepath.Base(path), rule, bytes.TrimSpace(b))
		return nil
	}
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return err
	}
	if err := add("Go "+strings.TrimPrefix(runtime.Version(), "go"), filepath.Join(strings.TrimSpace(string(goroot)), "LICENSE")); err != nil {
		return err
	}
	for _, m := range mods {
		entries, err := os.ReadDir(m.dir)
		if err != nil {
			return err
		}
		found := false
		for _, e := range entries {
			if e.Type().IsRegular() && licenceFile.MatchString(e.Name()) && filepath.Ext(e.Name()) != ".go" {
				found = true
				if err := add(m.name, filepath.Join(m.dir, e.Name())); err != nil {
					return err
				}
			}
		}
		if !found {
			return fmt.Errorf("%s has no licence file", m.name)
		}
	}
	assets := "internal/webapp/static/assets"
	for _, a := range [][2]string{
		{"Geist", "fonts/OFL-Geist.txt"}, {"Martian Mono", "fonts/OFL-MartianMono.txt"}, {"Lucide", "LICENSE-lucide.txt"},
	} {
		if err := add(a[0], filepath.Join(assets, a[1])); err != nil {
			return err
		}
	}
	return os.WriteFile(out, buf.Bytes(), 0o644)
}

// cleanSignature zeroes what codesign leaves after the signature in each
// architecture's reserved space. Some macOS versions leave whatever was in
// memory there, so signing the same program twice gives different files. The
// space is past the end of the signature and nothing reads it.
func cleanSignature(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fat, err := macho.NewFatFile(bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer fat.Close()
	const (
		lcCodeSignature = 0x1d
		superBlobMagic  = 0xfade0cc0
	)
	for _, arch := range fat.Arches {
		signed := false
		for _, l := range arch.Loads {
			raw := l.Raw()
			if arch.ByteOrder.Uint32(raw) != lcCodeSignature {
				continue
			}
			start := int(arch.Offset) + int(arch.ByteOrder.Uint32(raw[8:]))
			space := b[start:][:arch.ByteOrder.Uint32(raw[12:])]
			if binary.BigEndian.Uint32(space) != superBlobMagic {
				return fmt.Errorf("%s: unexpected code signature", arch.Cpu)
			}
			clear(space[binary.BigEndian.Uint32(space[4:]):])
			signed = true
		}
		if !signed {
			return fmt.Errorf("%s: not signed", arch.Cpu)
		}
	}
	return os.WriteFile(path, b, 0o755)
}

// zipApp archives an app bundle: entries in name order, one timestamp,
// modes 0755 or 0644.
func zipApp(app, out string) error {
	epoch, err := strconv.ParseInt(os.Getenv("SOURCE_DATE_EPOCH"), 10, 64)
	if err != nil {
		return fmt.Errorf("SOURCE_DATE_EPOCH: %w", err)
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	err = filepath.WalkDir(app, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(filepath.Dir(app), path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h := &zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Deflate, Modified: time.Unix(epoch, 0).UTC()}
		switch {
		case d.IsDir():
			h.Name += "/"
			h.Method = zip.Store
			h.SetMode(fs.ModeDir | 0o755)
		case !info.Mode().IsRegular():
			return fmt.Errorf("%s is not a regular file", path)
		case info.Mode()&0o100 != 0:
			h.SetMode(0o755)
		default:
			h.SetMode(0o644)
		}
		w, err := z.CreateHeader(h)
		if err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(w, f)
		return err
	})
	if err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	return os.WriteFile(out, buf.Bytes(), 0o644)
}
