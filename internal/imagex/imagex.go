// Package imagex prepares images for Claude: decoded (PNG, JPEG, GIF,
// WebP, BMP, TIFF; HEIC through macOS's sips), optionally cropped at full
// resolution, scaled down to fit (1568 px on the long side by default:
// what Claude's vision uses without downscaling it again), and encoded
// compactly (JPEG for opaque images, PNG for transparent ones).
package imagex

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	"golang.org/x/image/tiff"
	"golang.org/x/image/webp"
)

// DefaultMaxSize is the default long side, in pixels.
const DefaultMaxSize = 1568

// MaxMaxSize is the largest long side one can ask for (Claude's limit).
const MaxMaxSize = 8000

// maxBytes keeps an encoded image within what a tool result carries
// comfortably; a bigger one is re-encoded smaller.
const maxBytes = 1 << 20

// Crop is a region of the original image, in its pixels.
type Crop struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Options say what to return.
type Options struct {
	MaxSize int   // long side; 0: DefaultMaxSize
	Crop    *Crop // nil: the whole image
}

// Result is an image ready to return.
type Result struct {
	Data         []byte
	MIMEType     string
	Format       string // the original's format: "png", "jpeg", …
	OrigW, OrigH int    // the original's size
	W, H         int    // what's returned
	Crop         *Crop  // the region returned, if cropped
}

// Scale is how the returned image relates to the original's pixels (1:
// full resolution).
func (r Result) Scale() float64 {
	w := r.OrigW
	if r.Crop != nil {
		w = r.Crop.Width
	}
	if w == 0 {
		return 1
	}
	return float64(r.W) / float64(w)
}

// Sniff reports the image format of data's first bytes ("" if none).
func Sniff(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}):
		return "jpeg"
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "gif"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "webp"
	case bytes.HasPrefix(b, []byte("BM")) && len(b) > 14:
		return "bmp"
	case bytes.HasPrefix(b, []byte("II*\x00")), bytes.HasPrefix(b, []byte("MM\x00*")):
		return "tiff"
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		switch string(b[8:12]) {
		case "heic", "heix", "hevc", "heim", "heis", "mif1", "msf1", "avif":
			return "heic"
		}
	}
	return ""
}

// Prepare decodes an image, crops and scales it, and encodes the result.
func Prepare(data []byte, opts Options) (Result, error) {
	format := Sniff(data)
	img, err := decode(data, format)
	if err != nil {
		return Result{}, err
	}
	b := img.Bounds()
	res := Result{Format: format, OrigW: b.Dx(), OrigH: b.Dy()}
	if c := opts.Crop; c != nil {
		if c.Width <= 0 || c.Height <= 0 || c.X < 0 || c.Y < 0 || c.X >= res.OrigW || c.Y >= res.OrigH {
			return Result{}, fmt.Errorf("crop is outside the image (%d×%d px): x and y must be inside it, width and height positive", res.OrigW, res.OrigH)
		}
		r := image.Rect(c.X, c.Y, c.X+c.Width, c.Y+c.Height).Add(b.Min).Intersect(b)
		img = subImage(img, r)
		res.Crop = &Crop{X: r.Min.X - b.Min.X, Y: r.Min.Y - b.Min.Y, Width: r.Dx(), Height: r.Dy()}
	}
	limit := opts.MaxSize
	if limit <= 0 {
		limit = DefaultMaxSize
	}
	limit = min(limit, MaxMaxSize)
	img = fit(img, limit)
	opaque := isOpaque(img)
	for quality := 85; ; quality -= 15 {
		res.Data, res.MIMEType, err = encode(img, opaque, quality)
		if err != nil {
			return Result{}, err
		}
		if len(res.Data) <= maxBytes {
			break
		}
		// Too big for a tool result: less quality first, then smaller.
		if !opaque || quality <= 55 {
			sz := img.Bounds().Size()
			img = fit(img, max(sz.X, sz.Y)*3/4)
			quality = 100
		}
	}
	res.W, res.H = img.Bounds().Dx(), img.Bounds().Dy()
	return res, nil
}

func decode(data []byte, format string) (image.Image, error) {
	r := bytes.NewReader(data)
	switch format {
	case "png":
		return png.Decode(r)
	case "jpeg":
		return jpeg.Decode(r)
	case "gif":
		return gif.Decode(r) // the first frame
	case "webp":
		return webp.Decode(r)
	case "bmp":
		return bmp.Decode(r)
	case "tiff":
		return tiff.Decode(r)
	case "heic":
		return viaSips(data)
	}
	return nil, errors.New("not an image Pintu can read (PNG, JPEG, GIF, WebP, BMP, TIFF or HEIC)")
}

// viaSips converts what Go can't decode (HEIC) with macOS's sips.
func viaSips(data []byte) (image.Image, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("HEIC images can only be read on macOS")
	}
	dir, err := os.MkdirTemp("", "pintu-img-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in, out := filepath.Join(dir, "in.heic"), filepath.Join(dir, "out.png")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		return nil, err
	}
	if b, err := exec.Command("/usr/bin/sips", "-s", "format", "png", in, "--out", out).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("converting the HEIC image: %v: %s", err, bytes.TrimSpace(b))
	}
	f, err := os.Open(out)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return png.Decode(f)
}

func subImage(img image.Image, r image.Rectangle) image.Image {
	if s, ok := img.(interface {
		SubImage(image.Rectangle) image.Image
	}); ok {
		return s.SubImage(r)
	}
	dst := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(dst, dst.Bounds(), img, r.Min, draw.Src)
	return dst
}

// fit scales img down (never up) so its long side is at most limit.
func fit(img image.Image, limit int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= limit && h <= limit {
		return img
	}
	if w >= h {
		h, w = limit*h/w, limit
	} else {
		w, h = limit*w/h, limit
	}
	dst := image.NewRGBA(image.Rect(0, 0, max1(w), max1(h)))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	return dst
}

func max1(n int) int { return max(n, 1) }

func isOpaque(img image.Image) bool {
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return o.Opaque()
	}
	return false
}

func encode(img image.Image, opaque bool, quality int) ([]byte, string, error) {
	var buf bytes.Buffer
	if opaque {
		if err := jpeg.Encode(&buf, flatten(img), &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/jpeg", nil
	}
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, img); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "image/png", nil
}

// flatten draws img over white (JPEG has no transparency).
func flatten(img image.Image) image.Image {
	if _, ok := img.(*image.YCbCr); ok {
		return img
	}
	b := img.Bounds()
	dst := image.NewRGBA(b)
	draw.Draw(dst, b, &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(dst, b, img, b.Min, draw.Over)
	return dst
}
