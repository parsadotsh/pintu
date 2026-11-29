package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

type thing struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

func testKeys() Keys { return Keys{Master: NewKey(), TailscaleState: NewKey()} }

func openTest(t *testing.T) (*DB, string, Keys) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "data", "session-gate.db")
	k := testKeys()
	db, err := Open(p, k)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, p, k
}

func TestRoundTripAndPersistence(t *testing.T) {
	db, p, k := openTest(t)
	if err := db.Put(KindSetting, "a", thing{"x", 1}); err != nil {
		t.Fatal(err)
	}
	if err := db.Put(KindSetting, "a", thing{"y", 2}); err != nil { // upsert
		t.Fatal(err)
	}
	db.Close()

	db2, err := Open(p, k)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var got thing
	if err := db2.Get(KindSetting, "a", &got); err != nil || got != (thing{"y", 2}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if err := db2.Get(KindSetting, "missing", &got); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := db2.Delete(KindSetting, "a"); err != nil {
		t.Fatal(err)
	}
	if err := db2.Get(KindSetting, "a", &got); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestFilePermissions(t *testing.T) {
	_, p, _ := openTest(t)
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("db mode %v", fi.Mode().Perm())
	}
	di, _ := os.Stat(filepath.Dir(p))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode().Perm())
	}
}

func TestWrongKeyRejected(t *testing.T) {
	db, p, k := openTest(t)
	db.Put(KindSetting, "a", thing{"x", 1})
	db.Close()
	if _, err := Open(p, Keys{Master: NewKey(), TailscaleState: k.TailscaleState}); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("wrong key: %v", err)
	}
}

func TestPlaintextNotOnDisk(t *testing.T) {
	db, p, _ := openTest(t)
	db.Put(KindSetting, "a", thing{"very-secret-value", 1})
	db.AppendAudit(map[string]string{"cmd": "another-secret"})
	db.WriteTailscaleState("_machinekey", []byte("node-private-key"))
	db.Close()
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(p + suffix)
		if err != nil {
			continue
		}
		for _, s := range []string{"very-secret-value", "another-secret", "node-private-key"} {
			if bytes.Contains(b, []byte(s)) {
				t.Fatalf("%q found in plaintext in %s", s, filepath.Base(p+suffix))
			}
		}
	}
}

// Moving a sealed blob to another row (e.g. turning a push subscription into
// a passkey) must be detected.
func TestSwappedBlobDetected(t *testing.T) {
	db, _, _ := openTest(t)
	db.Put(KindPushSub, "x", thing{"attacker", 1})
	if _, err := db.sql.Exec(`UPDATE records SET kind = ? WHERE kind = ?`, KindPasskey, KindPushSub); err != nil {
		t.Fatal(err)
	}
	var got thing
	if err := db.Get(KindPasskey, "x", &got); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("swapped blob: %v", err)
	}
	if _, err := List[thing](db, KindPasskey); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("List with swapped blob: %v", err)
	}
}

func TestTamperedBlobDetected(t *testing.T) {
	db, _, _ := openTest(t)
	db.Put(KindSetting, "a", thing{"x", 1})
	var data []byte
	db.sql.QueryRow(`SELECT data FROM records`).Scan(&data)
	data[len(data)-1] ^= 1
	db.sql.Exec(`UPDATE records SET data = ?`, data)
	var got thing
	if err := db.Get(KindSetting, "a", &got); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("tampered blob: %v", err)
	}
}

func TestRefusesToAdoptForeignData(t *testing.T) {
	p := filepath.Join(t.TempDir(), "db")
	sdb, _ := sql.Open("sqlite", "file:"+p)
	sdb.Exec(schema)
	sdb.Exec(`INSERT INTO records VALUES ('passkey', 'x', x'00')`)
	sdb.Close()
	if _, err := Open(p, testKeys()); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("db with records but no check value: %v", err)
	}
}

func TestList(t *testing.T) {
	db, _, _ := openTest(t)
	db.Put(KindPasskey, "a", thing{"a", 1})
	db.Put(KindPasskey, "b", thing{"b", 2})
	db.Put(KindPushSub, "c", thing{"c", 3})
	m, err := List[thing](db, KindPasskey)
	if err != nil || len(m) != 2 || m["b"].N != 2 {
		t.Fatalf("List: %v %v", m, err)
	}
}

func TestAudit(t *testing.T) {
	db, _, _ := openTest(t)
	for i := 1; i <= 10; i++ {
		seq, err := db.AppendAudit(thing{"e", i})
		if err != nil || seq != int64(i) {
			t.Fatalf("append %d: seq=%d err=%v", i, seq, err)
		}
	}
	page, err := db.Audit(0, 3)
	if err != nil || len(page) != 3 || page[0].Seq != 10 || page[2].Seq != 8 {
		t.Fatalf("first page: %+v %v", page, err)
	}
	page, _ = db.Audit(8, 100)
	if len(page) != 7 || page[0].Seq != 7 {
		t.Fatalf("second page: %d entries", len(page))
	}
	var e thing
	json.Unmarshal(page[0].Data, &e)
	if e.N != 7 {
		t.Fatalf("decoded %+v", e)
	}
	if err := db.PruneAudit(4); err != nil {
		t.Fatal(err)
	}
	page, _ = db.Audit(0, 100)
	if len(page) != 4 || page[3].Seq != 7 {
		t.Fatalf("after prune: %+v", page)
	}
	// Reordering audit rows is detected (seq is bound into the seal).
	db.sql.Exec(`UPDATE audit SET seq = seq + 100 WHERE seq = 10`)
	if _, err := db.Audit(0, 100); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("renumbered audit row: %v", err)
	}
}

func TestTailscaleStateUsesSeparateKey(t *testing.T) {
	db, p, k := openTest(t)
	if _, err := db.ReadTailscaleState("x"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	db.WriteTailscaleState("x", []byte("state"))
	got, err := db.ReadTailscaleState("x")
	if err != nil || string(got) != "state" {
		t.Fatalf("%q %v", got, err)
	}
	db.Close()
	db2, err := Open(p, Keys{Master: k.Master, TailscaleState: NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if _, err := db2.ReadTailscaleState("x"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("state readable with wrong TS key: %v", err)
	}
	db2.WriteTailscaleState("x", nil)
	if _, err := db2.ReadTailscaleState("x"); !errors.Is(err, ErrNotFound) {
		t.Fatal("nil write should delete")
	}
}
