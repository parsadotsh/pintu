package audit

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/parsadotsh/session-gate/internal/store"
)

func TestRecordAndPage(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "db"), store.Keys{Master: store.NewKey(), TailscaleState: store.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l := New(db, slog.New(slog.NewTextHandler(io.Discard, nil)), 1000)
	l.Record(Entry{Event: EventToolCall, Tool: "run_command", Outcome: OutcomeOK, Summary: "ls", Detail: map[string]any{"exit_code": 0}})
	l.Record(Entry{Event: EventAuthFailed, Outcome: OutcomeDenied, Summary: "bad key", Source: "1.2.3.4"})
	items, err := l.Page(0, 10)
	if err != nil || len(items) != 2 {
		t.Fatalf("%v %v", items, err)
	}
	if items[0].Event != EventAuthFailed || items[1].Tool != "run_command" || items[1].Time.IsZero() {
		t.Fatalf("unexpected items %+v", items)
	}
	if items[1].Detail["exit_code"].(float64) != 0 {
		t.Fatalf("detail %+v", items[1].Detail)
	}
}
