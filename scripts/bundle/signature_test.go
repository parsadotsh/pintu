package main

import (
	"crypto/sha1"
	"encoding/hex"
	"testing"
)

// The bytes are from csreq -b on a Mac.
func TestCompiledRequirement(t *testing.T) {
	const want = "fade0c000000004c00000001000000060000000200000012636f6d70757465722e70696e74752e6170700000" +
		"00000004000000000000001423cdb4ee04d9f6f1d41fbacbde4023a5f524d980"
	var cert [sha1.Size]byte
	hex.Decode(cert[:], []byte("23cdb4ee04d9f6f1d41fbacbde4023a5f524d980"))
	if got := hex.EncodeToString(compiledRequirement("computer.pintu.app", cert)); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
