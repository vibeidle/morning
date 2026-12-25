// Package plugins holds the built-in plugin packages embedded into the binary.
package plugins

import (
	"embed"
	"io/fs"
)

var embeddedFiles embed.FS

// Files contains the embedded built-in plugin packages.
var Files fs.FS = embeddedFiles
