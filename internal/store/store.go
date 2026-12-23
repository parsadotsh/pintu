// Package store is Pintu's database: SQLite in which every row's
// payload is sealed with AES-256-GCM.
//
// Only random identifiers, record kinds and audit sequence numbers are stored
// in the clear. The associated data of each seal binds it to its table, kind
// and id, so sealed blobs cannot be moved between rows undetected.
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	_ "modernc.org/sqlite"
)

// Errors.
var (
	ErrNotFound = errors.New("not found")
	// ErrWrongKey means the database was created with a different key (or
	// has been tampered with).
	ErrWrongKey = errors.New("the database cannot be decrypted with the key from the keychain")
	ErrCorrupt  = errors.New("a database record failed authentication (corrupted or tampered with)")
)

// Record kinds.
const (
	KindPasskey  = "passkey"
	KindPushSub  = "push_subscription"
	KindSession  = "session"
	KindChat     = "chat" // chats' IDs (pintu_chat), for grouping the activity log
	KindSetting  = "setting"
	KindClient   = "oauth_client" // OAuth clients registered dynamically (DCR)
	KindGrant    = "oauth_grant"  // OAuth grants (refresh token hashes)
	auditTable   = "audit"
	recordsTable = "records"
	tsTable      = "tsstate"
)

const schemaVersion = 1

const schema = `
CREATE TABLE IF NOT EXISTS meta    (k TEXT PRIMARY KEY, v BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS records (kind TEXT NOT NULL, id TEXT NOT NULL, data BLOB NOT NULL, PRIMARY KEY (kind, id));
CREATE TABLE IF NOT EXISTS audit   (seq INTEGER PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS tsstate (id TEXT PRIMARY KEY, data BLOB NOT NULL);
`

// The "session-gate" strings here and in aad are part of the
// format of existing databases (Pintu's first name): never change them.
const checkPlaintext = "session-gate database key check"

// Keys are the two data keys, 32 bytes each.
type Keys struct {
	Master         []byte // records and audit log
	TailscaleState []byte // Tailscale node state
}

// DB is an open database.
type DB struct {
	sql    *sql.DB
	master cipher.AEAD
	ts     cipher.AEAD
	mu     sync.Mutex // serialises audit appends
}

// Exists reports whether a database file exists at path.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Open opens (creating if necessary) the database at path.
func Open(path string, keys Keys) (*DB, error) {
	master, err := newAEAD(keys.Master)
	if err != nil {
		return nil, fmt.Errorf("master key: %w", err)
	}
	ts, err := newAEAD(keys.TailscaleState)
	if err != nil {
		return nil, fmt.Errorf("tailscale state key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Create the file ourselves so it is never world-readable; SQLite gives
	// the -wal and -shm files the same permissions.
	if f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600); err != nil {
		return nil, err
	} else {
		f.Close()
	}
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sdb.SetMaxOpenConns(1)
	db := &DB{sql: sdb, master: master, ts: ts}
	if err := db.init(); err != nil {
		sdb.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) init() error {
	if _, err := db.sql.Exec(schema); err != nil {
		return fmt.Errorf("creating schema: %w", err)
	}
	var check []byte
	err := db.sql.QueryRow(`SELECT v FROM meta WHERE k = 'check'`).Scan(&check)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var n int
		if err := db.sql.QueryRow(`SELECT (SELECT COUNT(*) FROM records) + (SELECT COUNT(*) FROM audit)`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrWrongKey // data without a check value: not ours to adopt
		}
		sealed := seal(db.master, []byte(checkPlaintext), aad("meta", "", "check"))
		_, err := db.sql.Exec(`INSERT INTO meta (k, v) VALUES ('check', ?), ('schema_version', ?)`, sealed, []byte(strconv.Itoa(schemaVersion)))
		return err
	case err != nil:
		return err
	}
	pt, err := open(db.master, check, aad("meta", "", "check"))
	if err != nil || string(pt) != checkPlaintext {
		return ErrWrongKey
	}
	return nil
}

// Close closes the database.
func (db *DB) Close() error { return db.sql.Close() }

// Put stores v (JSON-encoded, sealed) under kind/id, replacing any previous value.
func (db *DB) Put(kind, id string, v any) error {
	pt, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = db.sql.Exec(`INSERT INTO records (kind, id, data) VALUES (?, ?, ?)
		ON CONFLICT (kind, id) DO UPDATE SET data = excluded.data`,
		kind, id, seal(db.master, pt, aad(recordsTable, kind, id)))
	return err
}

// Get loads kind/id into v.
func (db *DB) Get(kind, id string, v any) error {
	var data []byte
	err := db.sql.QueryRow(`SELECT data FROM records WHERE kind = ? AND id = ?`, kind, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	pt, err := open(db.master, data, aad(recordsTable, kind, id))
	if err != nil {
		return fmt.Errorf("%s/%s: %w", kind, id, ErrCorrupt)
	}
	return json.Unmarshal(pt, v)
}

// Delete removes kind/id. Deleting a missing record is not an error.
func (db *DB) Delete(kind, id string) error {
	_, err := db.sql.Exec(`DELETE FROM records WHERE kind = ? AND id = ?`, kind, id)
	return err
}

// List returns all records of kind, decoded into T, keyed by id.
func List[T any](db *DB, kind string) (map[string]T, error) {
	rows, err := db.sql.Query(`SELECT id, data FROM records WHERE kind = ?`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]T{}
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		pt, err := open(db.master, data, aad(recordsTable, kind, id))
		if err != nil {
			return nil, fmt.Errorf("%s/%s: %w", kind, id, ErrCorrupt)
		}
		var v T
		if err := json.Unmarshal(pt, &v); err != nil {
			return nil, fmt.Errorf("%s/%s: %w", kind, id, err)
		}
		out[id] = v
	}
	return out, rows.Err()
}

// AuditRow is one decrypted audit log entry.
type AuditRow struct {
	Seq  int64
	Data json.RawMessage
}

// AppendAudit appends v to the audit log and returns its sequence number.
func (db *DB) AppendAudit(v any) (int64, error) {
	pt, err := json.Marshal(v)
	if err != nil {
		return 0, err
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	var last sql.NullInt64
	if err := db.sql.QueryRow(`SELECT MAX(seq) FROM audit`).Scan(&last); err != nil {
		return 0, err
	}
	seq := last.Int64 + 1
	_, err = db.sql.Exec(`INSERT INTO audit (seq, data) VALUES (?, ?)`, seq,
		seal(db.master, pt, aad(auditTable, "", strconv.FormatInt(seq, 10))))
	return seq, err
}

// Audit returns up to limit entries with seq < before (0 = from the end),
// newest first.
func (db *DB) Audit(before int64, limit int) ([]AuditRow, error) {
	if before <= 0 {
		before = 1 << 62
	}
	rows, err := db.sql.Query(`SELECT seq, data FROM audit WHERE seq < ? ORDER BY seq DESC LIMIT ?`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRow
	for rows.Next() {
		var r AuditRow
		var data []byte
		if err := rows.Scan(&r.Seq, &data); err != nil {
			return nil, err
		}
		pt, err := open(db.master, data, aad(auditTable, "", strconv.FormatInt(r.Seq, 10)))
		if err != nil {
			return nil, fmt.Errorf("audit #%d: %w", r.Seq, ErrCorrupt)
		}
		r.Data = pt
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneAudit deletes all but the newest keep entries.
func (db *DB) PruneAudit(keep int) error {
	_, err := db.sql.Exec(`DELETE FROM audit WHERE seq <= (SELECT MAX(seq) FROM audit) - ?`, keep)
	return err
}

// ReadTailscaleState returns the Tailscale state blob for id.
func (db *DB) ReadTailscaleState(id string) ([]byte, error) {
	var data []byte
	err := db.sql.QueryRow(`SELECT data FROM tsstate WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	pt, err := open(db.ts, data, aad(tsTable, "", id))
	if err != nil {
		return nil, fmt.Errorf("tailscale state %q: %w", id, ErrCorrupt)
	}
	return pt, nil
}

// WriteTailscaleState stores (or, if data is nil, deletes) a Tailscale state blob.
func (db *DB) WriteTailscaleState(id string, data []byte) error {
	if data == nil {
		_, err := db.sql.Exec(`DELETE FROM tsstate WHERE id = ?`, id)
		return err
	}
	_, err := db.sql.Exec(`INSERT INTO tsstate (id, data) VALUES (?, ?)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data`, id, seal(db.ts, data, aad(tsTable, "", id)))
	return err
}

// NewKey returns a fresh random 32-byte key.
func NewKey() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return k
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("want a 32-byte key, got %d bytes", len(key))
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

const sealVersion = 1

func aad(table, kind, id string) []byte {
	return []byte("session-gate/v1\x00" + table + "\x00" + kind + "\x00" + id)
}

func seal(a cipher.AEAD, pt, ad []byte) []byte {
	out := make([]byte, 1+a.NonceSize(), 1+a.NonceSize()+len(pt)+a.Overhead())
	out[0] = sealVersion
	if _, err := rand.Read(out[1:]); err != nil {
		panic(err)
	}
	return a.Seal(out, out[1:], pt, ad)
}

func open(a cipher.AEAD, blob, ad []byte) ([]byte, error) {
	if len(blob) < 1+a.NonceSize()+a.Overhead() || blob[0] != sealVersion {
		return nil, ErrCorrupt
	}
	n := 1 + a.NonceSize()
	return a.Open(nil, blob[1:n], blob[n:], ad)
}
