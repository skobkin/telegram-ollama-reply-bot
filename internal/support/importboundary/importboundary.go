// Package importboundary is test support: it checks that a package never
// reaches a forbidden import, directly or through the module packages it
// imports. Only tests import it.
package importboundary

import (
	"fmt"
	"go/build"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ModulePath is the import path of this module.
const ModulePath = "telegram-ollama-reply-bot"

// IsForbidden reports whether path is one of the forbidden import paths or
// below one of them.
func IsForbidden(path string, forbidden []string) bool {
	for _, f := range forbidden {
		if path == f || strings.HasPrefix(path, f+"/") {
			return true
		}
	}

	return false
}

// FindViolation walks the non-test imports of the package in dir and of every
// module package it reaches. It returns the import chain to the first
// forbidden path, or nil. Packages outside the module are checked by path but
// not recursed into.
func FindViolation(moduleRoot, dir string, forbidden []string) ([]string, error) {
	seen := map[string]bool{}
	var walk func(dir string, chain []string) ([]string, error)
	walk = func(dir string, chain []string) ([]string, error) {
		pkg, err := build.ImportDir(dir, 0)
		if err != nil {
			return nil, fmt.Errorf("load %s: %w", dir, err)
		}
		for _, imp := range pkg.Imports {
			next := append(append([]string(nil), chain...), imp)
			if IsForbidden(imp, forbidden) {
				return next, nil
			}
			rel, ok := strings.CutPrefix(imp, ModulePath+"/")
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

// ModuleRoot returns the directory of go.mod above the test's working
// directory.
func ModuleRoot(t testing.TB) string {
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

// Check fails the test when the package under test (its working directory)
// reaches a forbidden import, naming the chain that leads there.
func Check(t testing.TB, name string, forbidden []string) {
	t.Helper()
	pkgDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	chain, err := FindViolation(ModuleRoot(t), pkgDir, forbidden)
	if err != nil {
		t.Fatal(err)
	}
	if chain != nil {
		rel := append([]string{name}, chain[1:]...)
		t.Fatalf("forbidden import reachable: %s", strings.Join(rel, " -> "))
	}
}
