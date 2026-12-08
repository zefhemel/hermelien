// Package buildinfo holds the version stamped into release builds with
// -ldflags (see scripts/build-release.sh):
//
//	-X hermelien/internal/buildinfo.Version=<short sha>
//	-X hermelien/internal/buildinfo.Commit=<full sha>
//	-X hermelien/internal/buildinfo.BuildTime=<RFC 3339 UTC>
//
// A plain `go build` leaves Version "dev".
package buildinfo

import (
	"fmt"
	"time"
)

var (
	Version   = "dev"
	Commit    = ""
	BuildTime = ""
)

// Dev reports whether this is an unstamped development build.
func Dev() bool { return Version == "dev" || Version == "" }

// Time is BuildTime parsed; zero when unset or malformed.
func Time() time.Time {
	t, err := time.Parse(time.RFC3339, BuildTime)
	if err != nil {
		return time.Time{}
	}
	return t
}

// String is the one-line version, e.g. "hermelien 1a2b3c4 (built 2026-12-08T10:00:00Z)".
func String() string {
	if BuildTime == "" {
		return "hermelien " + Version
	}
	return fmt.Sprintf("hermelien %s (built %s)", Version, BuildTime)
}
