//go:build linux

package historyd

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// hardenChildEnv marks the re-executed test binary that runs harden(): the
// process becomes non-dumpable for good, so the test process itself must not.
const hardenChildEnv = "HISTORYD_HARDEN_TEST_CHILD"

const hardenChildOK = "harden-child-ok"

func TestHardenDisablesCoreDumps(t *testing.T) {
	if os.Getenv(hardenChildEnv) == "1" {
		hardenChild(t)

		return
	}

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHardenDisablesCoreDumps$", "-test.count=1", "-test.v") //nolint:gosec // re-executes this test binary
	cmd.Env = append(os.Environ(), hardenChildEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), hardenChildOK) {
		t.Fatalf("child did not run the checks:\n%s", out)
	}

	if dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0); err != nil || dumpable == 0 {
		t.Errorf("the test process itself became non-dumpable (%d, %v)", dumpable, err)
	}
}

func hardenChild(t *testing.T) {
	if err := harden(); err != nil {
		t.Fatalf("harden: %v", err)
	}

	var lim unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_CORE, &lim); err != nil {
		t.Fatalf("getrlimit: %v", err)
	}
	if lim.Cur != 0 || lim.Max != 0 {
		t.Errorf("RLIMIT_CORE = %d/%d, want 0/0", lim.Cur, lim.Max)
	}

	dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	if err != nil {
		t.Fatalf("prctl(PR_GET_DUMPABLE): %v", err)
	}
	if dumpable != 0 {
		t.Errorf("PR_GET_DUMPABLE = %d, want 0", dumpable)
	}

	if !t.Failed() {
		t.Log(hardenChildOK)
	}
}
