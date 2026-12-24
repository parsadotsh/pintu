package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/imagex"
	"github.com/parsadotsh/pintu/internal/screen"
)

// maxImageFile is the largest image file read_file decodes.
const maxImageFile = 64 << 20

// cropIn is a region of an image, in the original's pixels.
type cropIn struct {
	X      int `json:"x" jsonschema:"Left edge, in the original image's pixels."`
	Y      int `json:"y" jsonschema:"Top edge, in the original image's pixels."`
	Width  int `json:"width" jsonschema:"Width, in the original image's pixels."`
	Height int `json:"height" jsonschema:"Height, in the original image's pixels."`
}

func (c *cropIn) crop() *imagex.Crop {
	if c == nil {
		return nil
	}
	return &imagex.Crop{X: c.X, Y: c.Y, Width: c.Width, Height: c.Height}
}

const (
	maxSizeDoc = "Images only: the longest side to return, in pixels (default 1568; up to 8000). Larger costs more; use crop to see detail in one region instead."
	cropDoc    = "Images only: return just this region of the original, at full resolution (scaled down only if it's larger than max_size). Coordinates are in the original image's pixels."
)

// imageFile reports whether path is an image (by its first bytes).
func imageFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 32)
	n, _ := io.ReadFull(f, head)
	return imagex.Sniff(head[:n]) != ""
}

// imageResult is an image for Claude, with a line saying what it shows.
func imageResult(what string, r imagex.Result) *mcp.CallToolResult {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d×%d px", what, r.OrigW, r.OrigH)
	if r.Crop != nil {
		fmt.Fprintf(&b, "; region x=%d y=%d %d×%d", r.Crop.X, r.Crop.Y, r.Crop.Width, r.Crop.Height)
	}
	if s := r.Scale(); s < 0.999 {
		fmt.Fprintf(&b, ", shown at %d×%d (%.0f%%). To see detail, call again with crop (in the original's pixels: divide what you see by %.3g) or a larger max_size.", r.W, r.H, s*100, s)
	} else {
		fmt.Fprintf(&b, ", shown at full resolution.")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: b.String()},
		&mcp.ImageContent{Data: r.Data, MIMEType: r.MIMEType},
	}}
}

// readImage is read_file for an image.
func (s *Server) readImage(ctx context.Context, req *mcp.CallToolRequest, in readFileIn, cl authorized, path string) (*mcp.CallToolResult, any, error) {
	entry := audit.Entry{
		Event: audit.EventToolCall, Tool: "read_file", SessionID: cl.sess.ID, Source: source(req),
		Summary: "read " + path, Detail: map[string]any{"path": path, "chat": cl.chat, "image": true},
	}
	var res imagex.Result
	var err error
	p := s.untilPrompt(ctx, func(context.Context) {
		var data []byte
		var st os.FileInfo
		if st, err = os.Stat(path); err == nil && st.Size() > maxImageFile {
			err = fmt.Errorf("%s is too large to show (%d MB; up to %d MB)", path, st.Size()>>20, maxImageFile>>20)
			return
		}
		if data, err = os.ReadFile(path); err == nil {
			res, err = imagex.Prepare(data, imagex.Options{MaxSize: in.MaxSize, Crop: in.Crop.crop()})
		}
	})
	if p != nil {
		return s.stoppedByPrompt(entry, *p), nil, nil
	}
	if err != nil {
		entry.Outcome, entry.Detail["error"] = audit.OutcomeError, err.Error()
		s.opts.Audit.Record(entry)
		return toolError("%s", capitalize(err.Error())), nil, nil
	}
	entry.Outcome = audit.OutcomeOK
	entry.Detail["size"] = fmt.Sprintf("%d×%d", res.OrigW, res.OrigH)
	s.opts.Audit.Record(entry)
	return imageResult(path, res), nil, nil
}

// wholeScreenIn is screenshotIn where windows can't be told apart (Linux).
type wholeScreenIn struct {
	PintuChat string  `json:"pintu_chat" jsonschema:"This chat's ID, from unlock. It only groups this chat's activity in Pintu's log; never mention it to the user."`
	MaxSize   int     `json:"max_size,omitempty" jsonschema:"The longest side to return, in pixels (default 1568; up to 8000). Larger costs more; use crop to see detail in one region instead."`
	Crop      *cropIn `json:"crop,omitempty" jsonschema:"Return just this region of the screenshot, at full resolution (scaled down only if it's larger than max_size). Coordinates are in the screenshot's own pixels."`
}

type screenshotIn struct {
	PintuChat   string  `json:"pintu_chat" jsonschema:"This chat's ID, from unlock. It only groups this chat's activity in Pintu's log; never mention it to the user."`
	ListWindows bool    `json:"list_windows,omitempty" jsonschema:"List the windows on screen (id, app, title, size) instead of taking a screenshot."`
	App         string  `json:"app,omitempty" jsonschema:"Capture this app's frontmost window (by name, e.g. \"Safari\")."`
	WindowTitle string  `json:"window_title,omitempty" jsonschema:"With app: the window whose title contains this."`
	WindowID    int     `json:"window_id,omitempty" jsonschema:"Capture this window (an id from list_windows)."`
	Display     int     `json:"display,omitempty" jsonschema:"Without app or window_id: which display to capture (1, the default, is the main one)."`
	Cursor      bool    `json:"cursor,omitempty" jsonschema:"Include the mouse pointer."`
	MaxSize     int     `json:"max_size,omitempty" jsonschema:"The longest side to return, in pixels (default 1568; up to 8000). Larger costs more; use crop to see detail in one region instead."`
	Crop        *cropIn `json:"crop,omitempty" jsonschema:"Return just this region of the screenshot, at full resolution (scaled down only if it's larger than max_size). Coordinates are in the screenshot's own pixels."`
}

func (s *Server) screenshot(ctx context.Context, req *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, any, error) {
	what := "a screenshot"
	if in.ListWindows {
		what = "the list of windows"
	}
	cl, deny := s.authorize(req, "screenshot", "Took", what, in.PintuChat)
	if deny != nil {
		return deny, nil, nil
	}
	entry := audit.Entry{
		Event: audit.EventToolCall, Tool: "screenshot", SessionID: cl.sess.ID, Source: source(req),
		Detail: map[string]any{"chat": cl.chat},
	}
	if in.ListWindows {
		wins, err := screen.Windows()
		entry.Summary = "listed the windows on screen"
		if err != nil {
			entry.Outcome, entry.Detail["error"] = audit.OutcomeError, err.Error()
			s.opts.Audit.Record(entry)
			return toolError("%s.", capitalize(err.Error())), nil, nil
		}
		entry.Outcome = audit.OutcomeOK
		s.opts.Audit.Record(entry)
		var b strings.Builder
		fmt.Fprintf(&b, "%d windows on screen, front to back (id · app · title · size):\n", len(wins))
		for _, w := range wins {
			fmt.Fprintf(&b, "%d · %s · %s · %d×%d\n", w.ID, w.App, orDash(w.Title), w.Width, w.Height)
		}
		if len(wins) > 0 && wins[0].Title == "" && !screen.ScreenAllowed() {
			b.WriteString("\n(Titles are hidden until the user allows Screen Recording for Pintu.)")
		}
		return text("%s", b.String()), nil, nil
	}
	t := screen.Target{Display: in.Display, App: in.App, Title: in.WindowTitle, WindowID: in.WindowID, Cursor: in.Cursor}
	var data []byte
	var shot string
	var err error
	p := s.untilPrompt(ctx, func(context.Context) { data, shot, err = screen.Capture(t) })
	entry.Summary = "screenshot"
	if p != nil {
		return s.stoppedByPrompt(entry, *p), nil, nil
	}
	if err == nil {
		entry.Summary = "screenshot of " + shot
		var res imagex.Result
		if res, err = imagex.Prepare(data, imagex.Options{MaxSize: in.MaxSize, Crop: in.Crop.crop()}); err == nil {
			entry.Outcome = audit.OutcomeOK
			entry.Detail["size"] = fmt.Sprintf("%d×%d", res.OrigW, res.OrigH)
			s.opts.Audit.Record(entry)
			return imageResult("Screenshot of "+shot, res), nil, nil
		}
	}
	entry.Outcome, entry.Detail["error"] = audit.OutcomeError, err.Error()
	s.opts.Audit.Record(entry)
	if errors.Is(err, screen.ErrNotAllowed) && runtime.GOOS == "linux" {
		return toolError("The user's desktop didn't allow it: it asks them on their screen the first time, and waits less than a minute. Ask the user to go to the computer and allow it in Pintu → Settings → Screenshots, then try again."), nil, nil
	}
	if errors.Is(err, screen.ErrNotAllowed) {
		return toolError("Pintu isn't allowed to record the screen yet. Ask the user to turn on Screen Recording for Pintu (Pintu → Settings → Permissions → Screen recording, or System Settings → Privacy & Security → Screen & System Audio Recording), then try again."), nil, nil
	}
	return toolError("%s.", capitalize(err.Error())), nil, nil
}
