package web

import (
	"os/exec"
	"strings"
	"testing"
)

// The web packages are independent of the Telegram front-ends: they share
// settings and statistics only through the neutral packages.
func TestWebPackagesDoNotImportTelegramFrontEnds(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go tool not available")
	}

	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}

	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasSuffix(pkg, "/internal/adminui") || strings.Contains(pkg, "/internal/adminui/") ||
			strings.HasSuffix(pkg, "/internal/telegram") || strings.Contains(pkg, "/internal/telegram/") {
			t.Errorf("internal/web depends on %s", pkg)
		}
	}
}
