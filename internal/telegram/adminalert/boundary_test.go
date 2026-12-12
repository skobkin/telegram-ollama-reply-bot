package adminalert

import (
	"fmt"
	"go/build"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const modulePath = "telegram-ollama-reply-bot"

// forbiddenImports are the import paths (and everything below them) that
// the alert component must never reach, directly or transitively: it has to
// keep working when everything but Telegram is down.
var forbiddenImports = []string{
	modulePath + "/internal/adminconfig",
	modulePath + "/internal/persistence",
	modulePath + "/internal/llm",
	modulePath + "/internal/tooluse",
	modulePath + "/internal/execution",
	modulePath + "/internal/state",
	modulePath + "/internal/historyd",
	modulePath + "/internal/support/secretscrub", // kept out by rule, whatever it imports today
	"github.com/getsentry/sentry-go",
}

func isForbidden(path string, forbidden []string) bool {
	for _, f := range forbidden {
		if path == f || strings.HasPrefix(path, f+"/") {
			return true
		}
	}

	return false
}

// findImportViolation walks the non-test imports of the package in dir and of
// every module package it reaches. It returns the import chain to the first
// forbidden path, or nil. Packages outside the module are checked by path but
// not recursed into.
func findImportViolation(moduleRoot, dir string, forbidden []string) ([]string, error) {
	seen := map[string]bool{}
	var walk func(dir string, chain []string) ([]string, error)
	walk = func(dir string, chain []string) ([]string, error) {
		pkg, err := build.ImportDir(dir, 0)
		if err != nil {
			return nil, fmt.Errorf("load %s: %w", dir, err)
		}
		for _, imp := range pkg.Imports {
			next := append(append([]string(nil), chain...), imp)
			if isForbidden(imp, forbidden) {
				return next, nil
			}
			rel, ok := strings.CutPrefix(imp, modulePath+"/")
			if !ok || seen[imp] {
				continue
			}
			seen[imp] = true
			if found, err := walk(filepath.Join(moduleRoot, filepath.FromSlash(rel)), next); err != nil || found != nil {
				return found, err
			}
		}

		return nil, nil
	}

	return walk(dir, []string{dir})
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

func TestImportBoundary(t *testing.T) {
	root := moduleRoot(t)
	pkgDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	chain, err := findImportViolation(root, pkgDir, forbiddenImports)
	if err != nil {
		t.Fatal(err)
	}
	if chain != nil {
		rel := append([]string{"adminalert"}, chain[1:]...)
		t.Fatalf("forbidden import reachable: %s", strings.Join(rel, " -> "))
	}
}

// TestImportBoundaryDetectsViolations proves the walker can fail: the
// errreport package imports Sentry, so it must be reported with a chain.
func TestImportBoundaryDetectsViolations(t *testing.T) {
	root := moduleRoot(t)
	dir := filepath.Join(root, "internal", "support", "errreport")
	chain, err := findImportViolation(root, dir, []string{"github.com/getsentry/sentry-go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) < 2 || !strings.HasPrefix(chain[len(chain)-1], "github.com/getsentry/sentry-go") {
		t.Fatalf("expected a chain ending in sentry-go, got %v", chain)
	}
}

func TestIsForbiddenMatchesPathBoundaries(t *testing.T) {
	t.Parallel()
	forb := []string{modulePath + "/internal/llm"}
	for path, want := range map[string]bool{
		modulePath + "/internal/llm":         true,
		modulePath + "/internal/llm/ollama":  true,
		modulePath + "/internal/llmextra":    false,
		modulePath + "/internal/support/llm": false,
	} {
		if got := isForbidden(path, forb); got != want {
			t.Errorf("isForbidden(%q) = %v, want %v", path, got, want)
		}
	}
	if !isForbidden("github.com/getsentry/sentry-go/http", forbiddenImports) {
		t.Error("sentry-go subpackage must be forbidden")
	}
}
