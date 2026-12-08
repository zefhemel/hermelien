//go:build embedui

package web

import (
	"embed"
	"io/fs"
)

// The built PWA. A build with -tags embedui fails to compile without
// web/dist, and panics at startup if dist lacks the app shell, so a release
// can't ship without the frontend.
//
//go:embed all:dist
var dist embed.FS

func init() {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	for _, f := range []string{"index.html", "sw.js", "version.json"} {
		if _, err := fs.Stat(sub, f); err != nil {
			panic("web: the embedded dist is incomplete (run `pnpm build` in web/): " + err.Error())
		}
	}
	Dist = sub
}
