// Package webui embeds static assets for the built Web console.
//
// The web/ project's Vite build writes assets to dist/; the repository tracks only a placeholder.
// Without a build, index.html is absent, so HTTP returns an explicit unavailable error rather than an empty page.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Assets returns the console asset root; paths match browser URLs with the leading slash removed.
func Assets() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
