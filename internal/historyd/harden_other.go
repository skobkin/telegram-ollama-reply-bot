//go:build !linux

package historyd

// harden is a no-op outside Linux; the daemon is deployed on Linux only.
func harden() error {
	return nil
}
