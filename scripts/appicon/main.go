// Command appicon writes Pintu's app icon as a macOS .iconset folder (for
// iconutil), from the same image the app uses (internal/icon, drawn by
// peek.mjs here).
//
//	go run ./scripts/appicon <dir>
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/parsadotsh/session-gate/internal/icon"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: appicon <dir>")
		os.Exit(2)
	}
	set := filepath.Join(os.Args[1], "Pintu.iconset")
	if err := os.MkdirAll(set, 0o755); err != nil {
		panic(err)
	}
	for _, s := range []int{16, 32, 128, 256, 512} {
		write(filepath.Join(set, fmt.Sprintf("icon_%dx%d.png", s, s)), icon.MacPNG(s))
		write(filepath.Join(set, fmt.Sprintf("icon_%dx%d@2x.png", s, s)), icon.MacPNG(2*s))
	}
}

func write(path string, b []byte) {
	if err := os.WriteFile(path, b, 0o644); err != nil {
		panic(err)
	}
}
