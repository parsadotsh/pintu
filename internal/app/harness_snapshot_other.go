//go:build harness && !darwin

package app

func snapshot(panel bool) []byte { return nil }

func makeInvisible() {}
