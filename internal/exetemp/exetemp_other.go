//go:build !windows

package exetemp

import "testing"

func dir(t testing.TB) string { return t.TempDir() }
