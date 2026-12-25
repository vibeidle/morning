//go:build !windows

package update

// EnsureCompanion is a no-op outside Windows.
func EnsureCompanion(string) error {
	return nil
}
