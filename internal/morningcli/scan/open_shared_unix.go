//go:build unix

package scan

import "os"

// OpenSharedRead opens path for reading without blocking concurrent writers or atomic replacements.
func OpenSharedRead(path string) (*os.File, error) {
	return os.Open(path)
}
