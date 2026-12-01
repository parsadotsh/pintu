package permissions

import "testing"

// A TCC log line names the service and the responsible process (see
// session-gate.log on 2026-11-30: ls in Downloads, run by Pintu).
func TestParsePrompt(t *testing.T) {
	msg := `AUTHREQ_PROMPTING: msgID=32272.2144, service=kTCCServiceSystemPolicyDownloadsFolder, subject=Sub:{computer.pintu.app}Resp:{TCCDProcess: identifier=computer.pintu.app, pid=63617, auid=501, euid=501, responsible_path=/Applications/Pintu.app/Contents/MacOS/Pintu, binary_path=/Applications/Pintu.app/Contents/MacOS/Pintu},`
	p, ok := parsePrompt(msg, "63617")
	if !ok || p.What != "your Downloads folder" {
		t.Fatalf("%+v %v", p, ok)
	}
	if _, ok := parsePrompt(msg, "1"); ok {
		t.Fatal("another process's prompt")
	}
	if _, ok := parsePrompt("AUTHREQ_SUBJECT: msgID=1, subject=x,", "63617"); ok {
		t.Fatal("not a prompt")
	}
}

func TestLookAndState(t *testing.T) {
	home := t.TempDir()
	m := New(home, nil)
	st := m.State()
	if !supported {
		if st.Supported {
			t.Fatal("supported off macOS")
		}
		return
	}
	// Never asked: never looked at (looking would prompt).
	for _, f := range st.Folders {
		if f.Status != NotAsked {
			t.Fatalf("%s: %s", f.ID, f.Status)
		}
	}
	m.asked["downloads"] = true
	m.cached = m.cached.AddDate(-1, 0, 0)
	for _, f := range m.State().Folders {
		if f.ID == "downloads" && f.Status != Allowed { // a temp folder: nothing to grant
			t.Fatalf("downloads: %s", f.Status)
		}
	}
}
