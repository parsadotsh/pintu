//go:build !linux

package secrets

const place = "the OS keychain"

func wake() error { return nil }

func explain(err error) error { return err }
