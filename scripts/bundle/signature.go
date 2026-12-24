package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"debug/macho"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// requirement writes what macOS will remember a signed Pintu by, compiled the
// way csreq does: identifier "computer.pintu.app" and certificate leaf = H"…".
// (internal/update asks the same of an update, in words.)
func requirement(certFile, out string) error {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return err
	}
	b, _ := pem.Decode(raw)
	if b == nil || b.Type != "CERTIFICATE" {
		return fmt.Errorf("%s has no certificate", certFile)
	}
	return os.WriteFile(out, compiledRequirement("computer.pintu.app", sha1.Sum(b.Bytes)), 0o644)
}

func compiledRequirement(id string, cert [sha1.Size]byte) []byte {
	const (
		magic         = 0xfade0c00
		kindExpr      = 1
		opIdent       = 2
		opCertHash    = 4
		opAnd         = 6
		leafCertIndex = 0
	)
	var e []byte
	num := func(ns ...uint32) {
		for _, n := range ns {
			e = binary.BigEndian.AppendUint32(e, n)
		}
	}
	data := func(b []byte) {
		num(uint32(len(b)))
		e = append(e, b...)
		for len(e)%4 != 0 {
			e = append(e, 0)
		}
	}
	num(kindExpr, opAnd, opIdent)
	data([]byte(id))
	num(opCertHash, leafCertIndex)
	data(cert[:])
	head := binary.BigEndian.AppendUint32(nil, magic)
	return append(binary.BigEndian.AppendUint32(head, uint32(len(e)+8)), e...)
}

// sameButSignature reports an error unless two zips of the app hold the same
// files, apart from the code signature. It needs no Mac, unlike
// scripts/signing/unsign.sh, which gives the unsigned bytes back.
func sameButSignature(a, b string) error {
	fa, err := unsignedFiles(a)
	if err != nil {
		return fmt.Errorf("%s: %w", a, err)
	}
	fb, err := unsignedFiles(b)
	if err != nil {
		return fmt.Errorf("%s: %w", b, err)
	}
	if len(fa) != len(fb) {
		return errors.New("they don't have the same files")
	}
	for name, x := range fa {
		if y, ok := fb[name]; !ok || !bytes.Equal(x, y) {
			return fmt.Errorf("%s isn't the same in both", name)
		}
	}
	return nil
}

func unsignedFiles(path string) (map[string][]byte, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	files := map[string][]byte{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			return nil, err
		}
		if _, twice := files[f.Name]; twice {
			return nil, fmt.Errorf("%s is in it twice", f.Name)
		}
		switch {
		case strings.HasSuffix(f.Name, "/_CodeSignature/CodeResources"):
			b = nil // the signature's list of the files compared here
		case strings.HasSuffix(f.Name, "/Contents/MacOS/Pintu"):
			if b, err = unsignedProgram(b); err != nil {
				return nil, fmt.Errorf("%s: %w", f.Name, err)
			}
		}
		// The kind of file and its permissions count too.
		files[f.Name] = append([]byte(f.Mode().String()+"\n"), b...)
	}
	return files, nil
}

// unsignedProgram is a universal program up to the signature of each
// architecture, with the numbers that depend on the signature's size zeroed.
func unsignedProgram(b []byte) ([]byte, error) {
	fat, err := macho.NewFatFile(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer fat.Close()
	const (
		lcSegment64     = 0x19
		lcCodeSignature = 0x1d
		header64        = 32
	)
	var out []byte
	for _, arch := range fat.Arches {
		p := bytes.Clone(b[arch.Offset:][:arch.Size])
		at, end := header64, -1
		for _, l := range arch.Loads {
			raw := p[at:][:len(l.Raw())]
			at += len(raw)
			switch arch.ByteOrder.Uint32(raw) {
			case lcSegment64:
				if string(bytes.TrimRight(raw[8:24], "\x00")) == "__LINKEDIT" {
					clear(raw[32:40]) // size in memory
					clear(raw[48:56]) // size in the file
				}
			case lcCodeSignature:
				end = int(arch.ByteOrder.Uint32(raw[8:]))
				size := int(arch.ByteOrder.Uint32(raw[12:]))
				if end+size != len(p) {
					return nil, fmt.Errorf("%s: there is something after the signature", arch.Cpu)
				}
				clear(raw[12:16])
			}
		}
		if end < 0 {
			return nil, fmt.Errorf("%s: not signed", arch.Cpu)
		}
		out = fmt.Appendf(out, "%s %d\n", arch.Cpu, end)
		out = append(out, p[:end]...)
	}
	return out, nil
}
