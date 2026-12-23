// Command unlocktimeline prints, for each recent unlock request in Pintu's
// log, where the time went: Claude asking, the page opening on the phone,
// the passkey, the approval, and Claude coming back for the result.
//
//	go run ./scripts/unlocktimeline [data folder or log file] [-n requests]
//
// Without an argument it reads the default data folder's log.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	kv   = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S+)`)
	show = map[string]string{
		"unlock requested":                            "Claude asked to unlock",
		"unlock request page opened":                  "unlock page opened",
		"unlock request: passkey started":             "passkey started",
		"unlock request approved with a passkey":      "approved with a passkey",
		"unlock request: phone timings":               "phone timings",
		"unlock request: Claude asked for the result": "Claude came back for the result",
		"unlock request: Claude continued":            "Claude continued (its next call worked)",
	}
)

type event struct {
	at     time.Time
	what   string
	fields map[string]string
}

func main() {
	n := flag.Int("n", 5, "how many recent requests to show")
	flag.Parse()
	path := flag.Arg(0)
	if path == "" {
		// The folder of an installation from before Pintu's rename, if any.
		dir, _ := os.UserConfigDir()
		path = filepath.Join(dir, "session-gate", "session-gate.log")
		if _, err := os.Stat(path); err != nil {
			path = filepath.Join(dir, "Pintu", "pintu.log")
		}
	}
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		path = filepath.Join(path, "pintu.log")
	}
	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()

	byCode := map[string][]event{}
	var order []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		fields := map[string]string{}
		for _, m := range kv.FindAllStringSubmatch(sc.Text(), -1) {
			fields[m[1]] = strings.Trim(m[2], `"`)
		}
		what, ok := show[fields["msg"]]
		code := fields["code"]
		if !ok || code == "" {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, fields["time"])
		if _, seen := byCode[code]; !seen {
			order = append(order, code)
		}
		byCode[code] = append(byCode[code], event{at, what, fields})
	}
	if len(order) == 0 {
		fmt.Println("No unlock requests in", path, "yet (passkey unlocks after this version is running).")
		return
	}
	if len(order) > *n {
		order = order[len(order)-*n:]
	}
	for _, code := range order {
		evs := byCode[code]
		start := evs[0].at
		for _, e := range evs {
			if e.what == "Claude asked to unlock" {
				start = e.at
			}
		}
		fmt.Printf("\nUnlock request %s (asked at %s)\n", code, start.Local().Format("15:04:05"))
		for _, e := range evs {
			d := e.at.Sub(start).Seconds()
			line := fmt.Sprintf("  %+7.1f s  %s", d, e.what)
			switch e.what {
			case "phone timings":
				line = fmt.Sprintf("             on the phone: page load %s · begin %s · passkey %s · finish %s",
					e.fields["page_load"], e.fields["begin_round_trip"], e.fields["passkey_on_phone"], e.fields["finish_round_trip"])
			case "Claude came back for the result":
				line += fmt.Sprintf(" (waited %s, %s)", e.fields["waited"], e.fields["state"])
			}
			fmt.Println(line)
		}
	}
	fmt.Println()
}
