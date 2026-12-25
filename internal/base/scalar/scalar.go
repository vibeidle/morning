// Package scalar provides pinned Scalar frontend assets for offline use and shared display settings.
// Each service owns its OpenAPI, page configuration, routes, and access policy; this package does not depend on Gin or application packages.
package scalar

import (
	"embed"
	"io/fs"
)

//go:embed scalar.js scalar.LICENSE scalar-reference.js
var assets embed.FS

// Assets returns a read-only filesystem of the Scalar bundle, shared display module, and license; each service explicitly mounts asset routes.
func Assets() fs.FS { return assets }
