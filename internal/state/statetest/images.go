package statetest

import (
	"context"
	"errors"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

// RunImageStoreTests runs the contract suite of state.ImageStore against
// stores built by newStore. Every subtest builds its own store, so the factory
// must not share state between calls. The suite is black-box: it knows no
// limits and no clock, so retention (byte limit, TTL) is tested by each
// backend itself.
func RunImageStoreTests(t *testing.T, newStore func(*testing.T) state.ImageStore) {
	t.Helper()

	suite := []struct {
		name string
		run  func(*testing.T, func(*testing.T) state.ImageStore)
	}{
		{"SetThenGet", testImageSetThenGet},
		{"GetManyReturnsOnlyHits", testImageGetManyReturnsOnlyHits},
		{"NilAndEmptyKeys", testImageNilAndEmptyKeys},
		{"StatsCountLookups", testImageStatsCountLookups},
		{"CancelledContext", testImageCancelledContext},
	}
	for _, tc := range suite {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t, newStore)
		})
	}
}

func imageSet(t *testing.T, store state.ImageStore, meta *state.ImageMeta, description string) {
	t.Helper()

	if err := store.Set(t.Context(), meta, description); err != nil {
		t.Fatalf("Set: %v", err)
	}
}

func imageGet(t *testing.T, store state.ImageStore, meta *state.ImageMeta) (string, bool) {
	t.Helper()

	got, ok, err := store.Get(t.Context(), meta)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	return got, ok
}

func imageGetMany(t *testing.T, store state.ImageStore, metas ...*state.ImageMeta) map[string]string {
	t.Helper()

	got, err := store.GetMany(t.Context(), metas)
	if err != nil {
		t.Fatalf("GetMany: %v", err)
	}
	if got == nil {
		t.Fatal("GetMany returned a nil map, want an empty one when nothing is cached")
	}

	return got
}

func imageStats(t *testing.T, store state.ImageStore) state.ImageStats {
	t.Helper()

	stats, err := store.Stats(t.Context())
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}

	return stats
}

func testImageSetThenGet(t *testing.T, newStore func(*testing.T) state.ImageStore) {
	store := newStore(t)
	meta := &state.ImageMeta{FileID: "file-1", FileUniqueID: "unique-1"}

	if got, ok := imageGet(t, store, meta); ok || got != "" {
		t.Fatalf("Get before Set = %q, %v; want a miss", got, ok)
	}

	imageSet(t, store, meta, "a red chart")
	if got, ok := imageGet(t, store, meta); !ok || got != "a red chart" {
		t.Fatalf("Get after Set = %q, %v; want the description", got, ok)
	}

	// The cache key is the unique file ID, so another file ID of the same
	// image hits.
	sameImage := &state.ImageMeta{FileID: "file-other", FileUniqueID: "unique-1"}
	if got, ok := imageGet(t, store, sameImage); !ok || got != "a red chart" {
		t.Fatalf("Get by the same unique ID = %q, %v; want the description", got, ok)
	}

	// Without a unique ID the file ID is the key.
	byFileID := &state.ImageMeta{FileID: "file-2"}
	imageSet(t, store, byFileID, "a cat")
	if got, ok := imageGet(t, store, &state.ImageMeta{FileID: "file-2"}); !ok || got != "a cat" {
		t.Fatalf("Get by file ID = %q, %v; want the description", got, ok)
	}

	// A second Set replaces the description.
	imageSet(t, store, meta, "a blue chart")
	if got, _ := imageGet(t, store, meta); got != "a blue chart" {
		t.Fatalf("Get after a second Set = %q, want the newer description", got)
	}
	if got := imageStats(t, store).Entries; got != 2 {
		t.Fatalf("Entries = %d, want 2: a replaced description is not a new entry", got)
	}
}

func testImageGetManyReturnsOnlyHits(t *testing.T, newStore func(*testing.T) state.ImageStore) {
	store := newStore(t)
	first := &state.ImageMeta{FileID: "f1", FileUniqueID: "u1"}
	second := &state.ImageMeta{FileID: "f2"}
	missing := &state.ImageMeta{FileID: "f3", FileUniqueID: "u3"}

	if got := imageGetMany(t, store, first, second); len(got) != 0 {
		t.Fatalf("GetMany on an empty store = %v, want no entries", got)
	}
	if got := imageGetMany(t, store); len(got) != 0 {
		t.Fatalf("GetMany of no images = %v, want no entries", got)
	}

	imageSet(t, store, first, "first")
	imageSet(t, store, second, "second")

	// The same image twice, and a miss between hits.
	got := imageGetMany(t, store, first, missing, second, first)
	want := map[string]string{"u1": "first", "f2": "second"}
	if len(got) != len(want) {
		t.Fatalf("GetMany = %v, want %v", got, want)
	}
	for key, description := range want {
		if got[key] != description {
			t.Fatalf("GetMany[%q] = %q, want %q", key, got[key], description)
		}
	}
	if _, ok := got["u3"]; ok {
		t.Fatal("GetMany returned an entry for an image that is not cached")
	}
}

func testImageNilAndEmptyKeys(t *testing.T, newStore func(*testing.T) state.ImageStore) {
	store := newStore(t)

	// Metas that have no cache key are ignored: never stored, never found, and
	// never an error.
	imageSet(t, store, nil, "no meta")
	imageSet(t, store, &state.ImageMeta{}, "no key")
	imageSet(t, store, &state.ImageMeta{Width: 10, Height: 10, FileSize: 100}, "no key but size")

	if got, ok := imageGet(t, store, nil); ok || got != "" {
		t.Fatalf("Get(nil) = %q, %v; want a miss", got, ok)
	}
	if got, ok := imageGet(t, store, &state.ImageMeta{}); ok || got != "" {
		t.Fatalf("Get of an empty key = %q, %v; want a miss", got, ok)
	}
	if got := imageGetMany(t, store, nil, &state.ImageMeta{}, nil); len(got) != 0 {
		t.Fatalf("GetMany of keyless metas = %v, want no entries", got)
	}

	present := &state.ImageMeta{FileID: "f1"}
	imageSet(t, store, present, "real")
	got := imageGetMany(t, store, nil, present, &state.ImageMeta{})
	if len(got) != 1 || got["f1"] != "real" {
		t.Fatalf("GetMany with keyless metas around a hit = %v, want only the hit", got)
	}

	stats := imageStats(t, store)
	if stats.Entries != 1 {
		t.Fatalf("Entries = %d, want 1: keyless metas are never stored", stats.Entries)
	}
}

func testImageStatsCountLookups(t *testing.T, newStore func(*testing.T) state.ImageStore) {
	store := newStore(t)
	cached := &state.ImageMeta{FileID: "f1"}
	absent := &state.ImageMeta{FileID: "f2"}

	if got := imageStats(t, store); got != (state.ImageStats{}) {
		t.Fatalf("Stats of a new store = %+v, want zero", got)
	}

	imageSet(t, store, cached, "described")
	imageGet(t, store, cached)                          // hit
	imageGet(t, store, absent)                          // miss
	imageGet(t, store, nil)                             // ignored, neither
	imageGetMany(t, store, cached, absent, absent, nil) // 1 hit, 2 misses, counted per key

	stats := imageStats(t, store)
	if stats.Entries != 1 || stats.ApproxBytes <= 0 {
		t.Fatalf("Entries = %d, ApproxBytes = %d; want one entry with a size", stats.Entries, stats.ApproxBytes)
	}
	if stats.Hits != 2 || stats.Misses != 3 {
		t.Fatalf("Hits = %d, Misses = %d; want 2 and 3", stats.Hits, stats.Misses)
	}
	if stats.Evictions != 0 {
		t.Fatalf("Evictions = %d, want 0 without pressure", stats.Evictions)
	}
}

func testImageCancelledContext(t *testing.T, newStore func(*testing.T) state.ImageStore) {
	store := newStore(t)
	cached := &state.ImageMeta{FileID: "f1"}
	imageSet(t, store, cached, "described")
	before := imageStats(t, store)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	if got, ok, err := store.Get(cancelled, cached); !errors.Is(err, context.Canceled) || ok || got != "" {
		t.Errorf("Get = %q, %v, %v on a canceled context; want context.Canceled and no result", got, ok, err)
	}
	if got, err := store.GetMany(cancelled, []*state.ImageMeta{cached}); !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Errorf("GetMany = %v, %v on a canceled context; want context.Canceled and no result", got, err)
	}
	if err := store.Set(cancelled, &state.ImageMeta{FileID: "f2"}, "new"); !errors.Is(err, context.Canceled) {
		t.Errorf("Set error = %v on a canceled context, want context.Canceled", err)
	}
	if got, err := store.Stats(cancelled); !errors.Is(err, context.Canceled) || got != (state.ImageStats{}) {
		t.Errorf("Stats = %+v, %v on a canceled context; want context.Canceled and zero", got, err)
	}

	// Nothing was written and nothing was counted.
	if _, ok := imageGet(t, store, &state.ImageMeta{FileID: "f2"}); ok {
		t.Error("Set on a canceled context stored an entry")
	}
	after := imageStats(t, store)
	if after.Entries != before.Entries || after.Hits != before.Hits {
		t.Errorf("Stats moved from %+v to %+v during canceled calls", before, after)
	}
}
