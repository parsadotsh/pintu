package permissions

import (
	"regexp"
	"strings"
	"time"
)

// Prompt is a macOS privacy prompt that Pintu (or a command it runs) has
// caused: it waits on the Mac until someone answers it.
type Prompt struct {
	Service string    // e.g. kTCCServiceSystemPolicyDownloadsFolder
	What    string    // "your Downloads folder"
	At      time.Time // when it appeared
}

var (
	serviceRe = regexp.MustCompile(`service=(kTCCService\w+)`)
	pidRe     = regexp.MustCompile(`Resp:\{TCCDProcess: identifier=[^,]*, pid=(\d+)`)
)

// parsePrompt reads a TCC "AUTHREQ_PROMPTING" log message, and reports
// whether it is a prompt for process pid.
func parsePrompt(msg string, pid string) (Prompt, bool) {
	if !strings.Contains(msg, "AUTHREQ_PROMPTING") {
		return Prompt{}, false
	}
	p := pidRe.FindStringSubmatch(msg)
	s := serviceRe.FindStringSubmatch(msg)
	if p == nil || s == nil || p[1] != pid {
		return Prompt{}, false
	}
	return Prompt{Service: s[1], What: describe(s[1]), At: time.Now()}, true
}

// describe names what a privacy service protects, for a message to the user.
func describe(service string) string {
	switch strings.TrimPrefix(service, "kTCCService") {
	case "SystemPolicyDesktopFolder":
		return "your Desktop folder"
	case "SystemPolicyDocumentsFolder":
		return "your Documents folder"
	case "SystemPolicyDownloadsFolder":
		return "your Downloads folder"
	case "FileProviderDomain", "FileProviderPresence":
		return "iCloud Drive or a cloud storage folder"
	case "SystemPolicyRemovableVolumes":
		return "an external drive"
	case "SystemPolicyNetworkVolumes":
		return "a network volume"
	case "SystemPolicyAppData", "SystemPolicyAppBundles":
		return "another app's data"
	case "Photos", "PhotosAdd":
		return "your Photos library"
	case "AddressBook":
		return "your Contacts"
	case "Calendar":
		return "your Calendar"
	case "Reminders":
		return "your Reminders"
	case "AppleEvents":
		return "control of another app"
	}
	return "a protected location"
}
