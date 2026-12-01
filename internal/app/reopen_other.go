//go:build !darwin

package app

import "errors"

// reopenWhenGone: app bundles are macOS only.
func reopenWhenGone(string) error { return errors.New("not a macOS app") }
