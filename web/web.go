// Package web holds the built PWA (web/dist) when the binary is built with
// -tags embedui (release builds; see scripts/build-release.sh). Without the
// tag Dist is nil, so `go build ./...` and `go test ./...` work in a fresh
// checkout without building the frontend; such a build serves web/dist from
// disk instead (see --static).
package web

import "io/fs"

// Dist is the embedded web/dist, or nil when built without -tags embedui.
var Dist fs.FS
