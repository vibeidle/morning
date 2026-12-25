// Package version provides version, platform, and Go module build information for the current executable.
// Inject the build version with -ldflags "-X github.com/vibeidle/morning/pkg/version.Version=v1.2.3".
// Without injection, the main module version is used, falling back to (dev). This package neither compares versions nor checks for updates.
package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
)

// Version is the linker injection target. Use Current to read the executable version.
var Version = "(dev)"

var readBuild = sync.OnceValues(func() (string, debug.BuildInfo) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return Version, debug.BuildInfo{}
	}
	return resolveVersion(Version, info.Main.Version), *info
})

// Current returns the linked version, the main module version, or (dev), in that order.
func Current() string {
	version, _ := readBuild()
	return version
}

func resolveVersion(linked, module string) string {
	if linked != "(dev)" {
		return linked
	}
	if module != "" {
		return module
	}
	return linked
}

// GetMore returns newline-terminated version information; when mod is true, it prefers complete, indented
// Go build info (including module dependencies and build settings), falling back to a version/platform summary when unavailable.
// Module versions in full build info come from the Go toolchain and are not overwritten by the linked Version value.
func GetMore(mod bool) string {
	version, info := readBuild()
	return formatMore(mod, version, info)
}

func formatMore(mod bool, version string, info debug.BuildInfo) string {
	if mod {
		if detail := info.String(); detail != "" {
			return "\t" + strings.ReplaceAll(strings.TrimSuffix(detail, "\n"), "\n", "\n\t") + "\n"
		}
	}
	return fmt.Sprintf("version %s %s %s/%s\n", version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}
