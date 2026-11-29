package human

import (
	"testing"
	"time"
)

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Second:                "less than a minute",
		time.Minute:                     "1 minute",
		45 * time.Minute:                "45 minutes",
		60 * time.Minute:                "1 hour",
		90 * time.Minute:                "90 minutes",
		12 * time.Hour:                  "12 hours",
		720 * time.Hour:                 "30 days",
		90 * 24 * time.Hour:             "90 days",
		47 * time.Hour:                  "47 hours",
		10*time.Minute + 20*time.Second: "10 minutes",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%v) = %q, want %q", d, got, want)
		}
	}
}
