package tools

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Command output is never lost: the first and last part of each stream go
// back to Claude inline, and once a stream no longer fits inline the whole
// stream is written to a file Claude can read or grep with the other tools.
// Saved files may contain secrets: they are readable only by the owner, are
// deleted when their session ends, and in any case after the retention
// period (see PruneOutputs).

// capture records one output stream (stdout or stderr).
type capture struct {
	headCap, tailCap int
	head             []byte
	tail             []byte // ring buffer once full
	tailPos          int    // next write position when the ring is full
	total            int64

	// Spilling to disk. Until the stream outgrows headCap+tailCap every byte
	// is in mem; at that point the file is created and seeded from mem.
	mem      []byte
	newFile  func() (*os.File, error) // nil: saving disabled
	file     *os.File
	path     string
	saved    int64
	maxSaved int64
	capped   bool
	saveErr  error
}

func newCapture(headCap, tailCap int, maxSaved int64, newFile func() (*os.File, error)) *capture {
	return &capture{headCap: headCap, tailCap: tailCap, maxSaved: maxSaved, newFile: newFile}
}

func (c *capture) Write(p []byte) (int, error) {
	n := len(p)
	c.total += int64(n)
	c.spill(p)
	if room := c.headCap - len(c.head); room > 0 {
		k := min(room, len(p))
		c.head = append(c.head, p[:k]...)
		p = p[k:]
	}
	c.writeTail(p)
	return n, nil // never fail the command because of output handling
}

func (c *capture) writeTail(p []byte) {
	if c.tailCap == 0 || len(p) == 0 {
		return
	}
	if len(p) >= c.tailCap {
		c.tail = append(c.tail[:0], p[len(p)-c.tailCap:]...)
		c.tailPos = 0
		return
	}
	for len(p) > 0 {
		if len(c.tail) < c.tailCap {
			k := min(c.tailCap-len(c.tail), len(p))
			c.tail = append(c.tail, p[:k]...)
			p = p[k:]
			continue
		}
		k := copy(c.tail[c.tailPos:], p)
		c.tailPos = (c.tailPos + k) % c.tailCap
		p = p[k:]
	}
}

// spill keeps the complete stream: in memory while it fits inline, then in
// a file.
func (c *capture) spill(p []byte) {
	limit := int64(c.headCap + c.tailCap)
	if c.file == nil && c.saveErr == nil && !c.capped {
		if c.total <= limit {
			c.mem = append(c.mem, p...)
			return
		}
		if c.newFile == nil {
			c.saveErr = errors.New("no output folder is configured")
			c.mem = nil
			return
		}
		f, err := c.newFile()
		if err != nil {
			c.saveErr = err
			c.mem = nil
			return
		}
		c.file, c.path = f, f.Name()
		seed := c.mem
		c.mem = nil
		c.writeFile(seed)
	}
	if c.file != nil {
		c.writeFile(p)
	}
}

func (c *capture) writeFile(p []byte) {
	if c.saved+int64(len(p)) > c.maxSaved {
		p = p[:c.maxSaved-c.saved]
		c.capped = true
	}
	n, err := c.file.Write(p)
	c.saved += int64(n)
	if err != nil {
		c.saveErr = err
	}
	if err != nil || c.capped {
		c.file.Close()
		c.file = nil
	}
}

// close finishes the saved file, if any.
func (c *capture) close() {
	if c.file != nil {
		if err := c.file.Close(); err != nil && c.saveErr == nil {
			c.saveErr = err
		}
		c.file = nil
	}
}

func (c *capture) tailBytes() []byte {
	if len(c.tail) < c.tailCap || c.tailPos == 0 {
		return c.tail
	}
	return append(append([]byte{}, c.tail[c.tailPos:]...), c.tail[:c.tailPos]...)
}

// Stream is one output stream as returned to Claude.
type Stream struct {
	Text      string // everything, or the head and tail around an elision marker
	Total     int64  // bytes produced
	Truncated bool   // Text is not the whole stream
	SavedPath string // file holding the whole stream ("" if it fit inline)
	SaveNote  string // why the file is missing or incomplete, if it is
}

func (c *capture) result() Stream {
	c.close()
	s := Stream{Total: c.total}
	if c.total <= int64(c.headCap+c.tailCap) {
		s.Text = toValidUTF8(append(append([]byte{}, c.head...), c.tailBytes()...))
		return s
	}
	head := trimPartialRune(c.head)
	tail := skipContinuationBytes(c.tailBytes())
	omitted := c.total - int64(len(head)+len(tail))
	s.Truncated = true
	s.SavedPath = c.path
	switch {
	case c.saveErr != nil && c.path == "":
		s.SaveNote = "the full output could not be saved: " + c.saveErr.Error()
	case c.saveErr != nil:
		s.SaveNote = fmt.Sprintf("saving stopped after %d bytes: %v", c.saved, c.saveErr)
	case c.capped:
		s.SaveNote = fmt.Sprintf("the saved file stops at the %d-byte limit", c.maxSaved)
	}
	s.Text = toValidUTF8(head) + fmt.Sprintf("\n… [%d bytes not shown] …\n", omitted) + toValidUTF8(tail)
	return s
}

func toValidUTF8(b []byte) string { return strings.ToValidUTF8(string(b), "�") }

// skipContinuationBytes drops UTF-8 continuation bytes at the start of b
// (the tail of a rune whose start was cut off).
func skipContinuationBytes(b []byte) []byte {
	for i := 0; i < utf8.UTFMax-1 && len(b) > 0 && !utf8.RuneStart(b[0]); i++ {
		b = b[1:]
	}
	return b
}

// ---- saved output files ----

const outputExt = ".txt"

var (
	tagRe        = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	outputNameRe = regexp.MustCompile(`^([a-z0-9_]+)-\d{8}-\d{6}-[0-9a-f]{8}\.(stdout|stderr)\.txt$`)
)

// outputFileFunc returns a function creating the saved-output file for one
// stream of one command. tag is the session id.
func (t *Tools) outputFileFunc(tag, stamp, stream string) func() (*os.File, error) {
	if t.cfg.OutputDir == "" {
		return nil
	}
	if !tagRe.MatchString(tag) {
		tag = "untagged"
	}
	return func() (*os.File, error) {
		if err := os.MkdirAll(t.cfg.OutputDir, 0o700); err != nil {
			return nil, err
		}
		name := fmt.Sprintf("%s-%s.%s%s", tag, stamp, stream, outputExt)
		return os.OpenFile(filepath.Join(t.cfg.OutputDir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
}

func outputStamp(now time.Time) string {
	b := make([]byte, 4)
	rand.Read(b)
	return now.Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// DeleteOutputs removes the saved outputs of a session.
func (t *Tools) DeleteOutputs(tag string) (int, error) {
	return t.removeOutputs(func(fileTag string, _ fs.FileInfo) bool { return fileTag == tag })
}

// PruneOutputs removes saved outputs that are older than the retention
// period or whose session is no longer active.
func (t *Tools) PruneOutputs(active func(tag string) bool, now time.Time) (int, error) {
	return t.removeOutputs(func(fileTag string, fi fs.FileInfo) bool {
		return now.Sub(fi.ModTime()) > t.cfg.OutputRetention || !active(fileTag)
	})
}

func (t *Tools) removeOutputs(match func(tag string, fi fs.FileInfo) bool) (int, error) {
	if t.cfg.OutputDir == "" {
		return 0, nil
	}
	entries, err := os.ReadDir(t.cfg.OutputDir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	var firstErr error
	for _, e := range entries {
		m := outputNameRe.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue // not ours: never touch it
		}
		fi, err := e.Info()
		if err != nil || !match(m[1], fi) {
			continue
		}
		if err := os.Remove(filepath.Join(t.cfg.OutputDir, e.Name())); err != nil && firstErr == nil {
			firstErr = err
		} else if err == nil {
			n++
		}
	}
	return n, firstErr
}
