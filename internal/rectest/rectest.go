// Package rectest lets tests use the Hermes recordings when they are there.
// The recordings (internal/hermes/testdata/recordings/*.jsonl) are captured
// from the owner's own Hermes install with cmd/hermes-probe and hold private
// details, so they are not committed; tests that need one skip without it.
package rectest

import (
	"os"
	"testing"
)

// Path returns path, or skips t if that recording is missing.
func Path(t testing.TB, path string) string {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Skipf("recording %s not available (record it with cmd/hermes-probe): %v", path, err)
	}
	return path
}

// Need skips t unless every recording exists.
func Need(t testing.TB, paths ...string) {
	t.Helper()
	for _, p := range paths {
		Path(t, p)
	}
}
