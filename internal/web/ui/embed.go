// Package ui holds the embedded templates and static assets of the web admin
// UI. Assets are served under content-hashed names with immutable caching: a
// changed file gets a new URL, so a cached copy can never be stale.
package ui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"
)

//go:embed templates static
var embedded embed.FS

// StaticPrefix is the URL prefix the assets are served under.
const StaticPrefix = "/static/"

// Templates returns the embedded page templates (layout.html and one file per
// page), rooted at the templates directory.
func Templates() fs.FS {
	sub, err := fs.Sub(embedded, "templates")
	if err != nil { // The directory is embedded at build time: unreachable.
		panic(err)
	}

	return sub
}

// Assets serves the embedded static files under content-hashed names
// (app.css becomes app.<hash>.css).
type Assets struct {
	byName   map[string]string // original name -> hashed name
	byHashed map[string]asset
}

type asset struct {
	data []byte
	etag string
	ctyp string
}

// NewAssets hashes every embedded static file.
func NewAssets() (*Assets, error) {
	sub, err := fs.Sub(embedded, "static")
	if err != nil {
		return nil, fmt.Errorf("static assets: %w", err)
	}

	return newAssets(sub)
}

func newAssets(fsys fs.FS) (*Assets, error) {
	a := &Assets{byName: map[string]string{}, byHashed: map[string]asset{}}

	// The static route matches a single path segment, so the walk is flat: a
	// subdirectory would hold files that could never be served.
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			if p != "." {
				return fmt.Errorf("static assets must be flat, found directory %q", p)
			}

			return nil
		}

		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}

		sum := sha256.Sum256(data)
		hash := hex.EncodeToString(sum[:])[:12]
		ext := path.Ext(p)
		hashed := strings.TrimSuffix(p, ext) + "." + hash + ext

		ctyp := mime.TypeByExtension(ext)
		if ctyp == "" {
			ctyp = "application/octet-stream"
		}

		a.byName[p] = hashed
		a.byHashed[hashed] = asset{data: data, etag: `"` + hash + `"`, ctyp: ctyp}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("hash static assets: %w", err)
	}

	return a, nil
}

// URL returns the hashed URL of an embedded asset.
func (a *Assets) URL(name string) (string, error) {
	h, ok := a.byName[name]
	if !ok {
		return "", fmt.Errorf("unknown static asset %q", name)
	}

	return StaticPrefix + h, nil
}

// Names lists the original asset names, sorted.
func (a *Assets) Names() []string {
	out := make([]string, 0, len(a.byName))
	for n := range a.byName {
		out = append(out, n)
	}

	sort.Strings(out)

	return out
}

// ServeFile serves the asset called file (the last URL segment). Only exact
// hashed names exist; everything else is 404.
func (a *Assets) ServeFile(w http.ResponseWriter, r *http.Request, file string) {
	as, ok := a.byHashed[file]
	if !ok {
		http.NotFound(w, r)

		return
	}

	h := w.Header()
	h.Set("Content-Type", as.ctyp)
	h.Set("ETag", as.etag)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(as.data))
}
