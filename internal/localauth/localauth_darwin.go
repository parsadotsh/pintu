//go:build darwin && cgo

package localauth

/*
#cgo CFLAGS: -x objective-c -fmodules
#cgo LDFLAGS: -framework LocalAuthentication -framework Foundation
#include <stdlib.h>

void *sg_la_new(void);
int   sg_la_can(void *ctx, char *err, int errlen);
int   sg_la_evaluate(void *ctx, const char *reason, char *err, int errlen);
void  sg_la_invalidate(void *ctx);
void  sg_la_free(void *ctx);
*/
import "C"

import (
	"context"
	"fmt"
	"unsafe"
)

// Result codes from localauth_darwin.m.
const (
	codeOK          = 0
	codeFailed      = 1
	codeCancelled   = 2
	codeUnavailable = 3
)

// Available reports whether owner authentication can be requested, and if
// not, why.
func Available() (bool, string) {
	ctx := C.sg_la_new()
	defer C.sg_la_free(ctx)
	var buf [256]C.char
	if C.sg_la_can(ctx, &buf[0], C.int(len(buf))) == codeOK {
		return true, ""
	}
	return false, C.GoString(&buf[0])
}

// Authenticate shows the system prompt "<app> is trying to <reason>." and
// blocks until the owner responds or ctx is cancelled (which dismisses the
// prompt).
func Authenticate(ctx context.Context, reason string) error {
	la := C.sg_la_new()
	defer C.sg_la_free(la)
	creason := C.CString(reason)
	defer C.free(unsafe.Pointer(creason))

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			C.sg_la_invalidate(la)
		case <-done:
		}
	}()

	var buf [256]C.char
	switch C.sg_la_evaluate(la, creason, &buf[0], C.int(len(buf))) {
	case codeOK:
		return nil
	case codeCancelled:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrCancelled
	case codeUnavailable:
		return fmt.Errorf("%w: %s", ErrUnavailable, C.GoString(&buf[0]))
	default:
		return fmt.Errorf("%w: %s", ErrFailed, C.GoString(&buf[0]))
	}
}

// CanSetUp: macOS needs nothing set up.
func CanSetUp() bool { return false }

// SetUp always fails: there is nothing to set up.
func SetUp(context.Context) error { return ErrUnavailable }

// What it's called: to the owner, and to Claude about the owner.
const (
	Name  = "Touch ID"
	Their = "Touch ID"
)
