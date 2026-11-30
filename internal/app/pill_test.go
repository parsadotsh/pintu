package app

import (
	"testing"
	"time"
)

// The time left on the menu-bar pill, rounded up so it never says 0m.
func TestTimeLeft(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "", -time.Second: "", 10 * time.Second: "1m", 4*time.Minute + 10*time.Second: "5m",
		15 * time.Minute: "15m", 99 * time.Minute: "99m", 100 * time.Minute: "2h", 8 * time.Hour: "8h",
	} {
		if got := timeLeft(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}
