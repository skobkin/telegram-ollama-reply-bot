package app

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	psqlite "telegram-ollama-reply-bot/internal/persistence/sqlite"
)

func newBufferLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer

	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

func TestWarnIfRootWarnsForUIDZero(t *testing.T) {
	logger, buf := newBufferLogger()

	warnIfRoot(logger, func() int { return 0 })

	out := buf.String()
	for _, want := range []string{"level=WARN", "runs as root", "10001:10001", "user:"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q lacks %q", out, want)
		}
	}
}

func TestWarnIfRootSilentForNonRoot(t *testing.T) {
	logger, buf := newBufferLogger()

	warnIfRoot(logger, func() int { return 10001 })

	if buf.Len() != 0 {
		t.Fatalf("unexpected log output: %q", buf.String())
	}
}

func TestReportStoreOpenFailureSentryCapture(t *testing.T) {
	cases := []struct {
		name         string
		err          error
		wantCaptured bool
	}{
		{"not writable", fmt.Errorf("%w: /data/db.sqlite", psqlite.ErrStoreNotWritable), false},
		{"other", errors.New("migration failed"), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old := captureException
			t.Cleanup(func() { captureException = old })
			var captured []error
			captureException = func(err error) { captured = append(captured, err) }
			logger, buf := newBufferLogger()

			reportStoreOpenFailure(logger, tc.err)

			if got := len(captured) == 1; got != tc.wantCaptured {
				t.Fatalf("captured = %v, want captured=%v", captured, tc.wantCaptured)
			}
			if !strings.Contains(buf.String(), "level=ERROR") {
				t.Errorf("failure was not logged at ERROR: %q", buf.String())
			}
		})
	}
}
