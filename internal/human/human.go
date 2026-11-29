// Package human formats values for people: "30 days", not "720.0 h".
package human

import (
	"fmt"
	"time"
)

// Duration formats d in the largest unit that reads naturally:
// "less than a minute", "1 minute", "45 minutes", "1 hour", "90 minutes",
// "12 hours", "30 days".
func Duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < 2*time.Hour && d%time.Hour != 0:
		return plural(int((d+30*time.Second)/time.Minute), "minute")
	case d < 48*time.Hour:
		return plural(int((d+30*time.Minute)/time.Hour), "hour")
	default:
		return plural(int((d+12*time.Hour)/(24*time.Hour)), "day")
	}
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}
