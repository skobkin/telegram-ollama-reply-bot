package importboundary

import (
	"path/filepath"
	"strings"
	"testing"
)

// The walker must be able to fail: the errreport package imports Sentry, so
// it is reported with a chain.
func TestFindViolationDetectsViolations(t *testing.T) {
	root := ModuleRoot(t)
	dir := filepath.Join(root, "internal", "support", "errreport")
	chain, err := FindViolation(root, dir, []string{"github.com/getsentry/sentry-go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) < 2 || !strings.HasPrefix(chain[len(chain)-1], "github.com/getsentry/sentry-go") {
		t.Fatalf("expected a chain ending in sentry-go, got %v", chain)
	}
}

func TestIsForbiddenMatchesPathBoundaries(t *testing.T) {
	t.Parallel()
	forb := []string{ModulePath + "/internal/llm", "github.com/getsentry/sentry-go"}
	for path, want := range map[string]bool{
		ModulePath + "/internal/llm":          true,
		ModulePath + "/internal/llm/ollama":   true,
		ModulePath + "/internal/llmextra":     false,
		ModulePath + "/internal/support/llm":  false,
		"github.com/getsentry/sentry-go/http": true,
	} {
		if got := IsForbidden(path, forb); got != want {
			t.Errorf("IsForbidden(%q) = %v, want %v", path, got, want)
		}
	}
}
