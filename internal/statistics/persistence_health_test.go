package statistics

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"
)

// Health hears about the store: a failed and a successful save, and nothing
// for a clean dataset, a snapshot that never reached the store, or a
// cancelled save.
func TestSaveHealthReportsStoreOutcomesOnly(t *testing.T) {
	store, ds := newFakeStore(), newFakeDataset("fake")
	var got []string
	p := NewPersister(PersisterConfig{
		Store:           store,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		Interval:        time.Hour,
		MaxPayloadBytes: 4,
		Health: func(dataset string, err error) {
			outcome := "ok"
			if err != nil {
				outcome = "failed"
			}
			got = append(got, dataset+" "+outcome)
		},
	}, ds)
	ctx := context.Background()
	flush := func() { _ = p.FlushNow(ctx, "fake") }

	flush() // clean: no information
	ds.mutate("too long for the limit")
	flush() // oversized: not the database
	ds.mutate("a")
	store.saveErr = errors.New("disk full")
	flush()
	store.saveErr = nil
	flush()
	flush() // clean again

	want := []string{"fake failed", "fake ok"}
	if !slices.Equal(got, want) {
		t.Fatalf("health = %v, want %v", got, want)
	}

	ds.mutate("b")
	cancelled, cancel := context.WithCancel(ctx)
	store.saveBlock = make(chan struct{})
	for len(store.saveEntered) > 0 {
		<-store.saveEntered
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = p.FlushNow(cancelled, "fake")
	}()
	waitFor(t, store.saveEntered, "the save")
	cancel()
	waitFor(t, done, "the flush")
	if !slices.Equal(got, want) {
		t.Fatalf("a cancelled save was reported: %v", got)
	}
}
