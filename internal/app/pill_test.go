package app

import (
	"runtime"
	"testing"
	"time"
)

// The time left on the menu-bar pill, rounded like the panel's ("3m" for
// 3:10, not "4m").
func TestTimeLeft(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "", -time.Second: "", 10 * time.Second: "<1m", 3*time.Minute + 10*time.Second: "3m", 3*time.Minute + 30*time.Second: "4m",
		15 * time.Minute: "15m", 60 * time.Minute: "1h", 89 * time.Minute: "1h", 8 * time.Hour: "8h", 49 * time.Hour: "2d",
	} {
		if got := timeLeft(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

// Erase restarts the Mac app through macOS when it runs from a bundle.
func TestAppBundle(t *testing.T) {
	want := ""
	if runtime.GOOS == "darwin" {
		want = "/Applications/Pintu.app"
	}
	if got := appBundle("/Applications/Pintu.app/Contents/MacOS/Pintu"); got != want {
		t.Fatalf("bundle: %q", got)
	}
	if got := appBundle("/usr/local/bin/pintu"); got != "" {
		t.Fatalf("bare binary: %q", got)
	}
}
