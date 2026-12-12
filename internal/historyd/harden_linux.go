//go:build linux

package historyd

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// harden keeps the daemon's memory, which holds chat history, out of core
// dumps and away from same-user ptrace and /proc/<pid>/mem readers: it sets
// RLIMIT_CORE to 0 (soft and hard) and makes the process non-dumpable.
func harden() error {
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: 0, Max: 0}); err != nil {
		return fmt.Errorf("historyd: disable core dumps: %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("historyd: make the process non-dumpable: %w", err)
	}

	return nil
}
