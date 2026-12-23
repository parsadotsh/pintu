package main

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"regexp"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"

	"github.com/parsadotsh/pintu/internal/icon"
)

func windowsIcon() (*winres.Icon, error) {
	var imgs []image.Image
	for _, px := range []int{16, 20, 24, 32, 40, 48, 64, 256} {
		img, err := png.Decode(bytes.NewReader(icon.AppPNG(px)))
		if err != nil {
			return nil, err
		}
		imgs = append(imgs, img)
	}
	return winres.NewIconFromImages(imgs)
}

// ico writes the icon file the installer uses.
func ico(out string) error {
	ic, err := windowsIcon()
	if err != nil {
		return err
	}
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := ic.SaveICO(f); err != nil {
		return err
	}
	return f.Close()
}

// resources gives a Windows program its icon, its version, and a manifest
// (sharp on high-density displays, the current look for dialogs, long paths).
func resources(exe, ver string) error {
	ic, err := windowsIcon()
	if err != nil {
		return err
	}
	rs := &winres.ResourceSet{}
	// Wails takes the window's icon from resource 3.
	if err := rs.SetIcon(winres.ID(3), ic); err != nil {
		return err
	}
	rs.SetManifest(winres.AppManifest{
		Identity:            winres.AssemblyIdentity{Name: "computer.pintu.app"},
		Compatibility:       winres.Win10AndAbove,
		ExecutionLevel:      winres.AsInvoker,
		DPIAwareness:        winres.DPIPerMonitorV2,
		LongPathAware:       true,
		UseCommonControlsV6: true,
	})
	num := regexp.MustCompile(`^v?(\d+\.\d+\.\d+)$`).FindStringSubmatch(ver)
	if num == nil {
		num = []string{"", "0.0.0"}
	}
	vi := version.Info{}
	vi.SetFileVersion(num[1])
	vi.SetProductVersion(num[1])
	for k, v := range map[string]string{
		version.ProductName: "Pintu", version.FileDescription: "Pintu", version.OriginalFilename: "Pintu.exe",
		version.CompanyName: "Parsa Shamaeezadeh", version.LegalCopyright: "Parsa Shamaeezadeh",
	} {
		if err := vi.Set(version.LangDefault, k, v); err != nil {
			return err
		}
	}
	rs.SetVersionInfo(vi)
	src, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := rs.WriteToEXE(&out, bytes.NewReader(src)); err != nil {
		return err
	}
	return os.WriteFile(exe, out.Bytes(), 0o755)
}
