package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	core "telegram-ollama-reply-bot/internal/adminui"
	"telegram-ollama-reply-bot/internal/vision"
)

// minimaxAgainst builds a MiniMax recognizer against a fake endpoint that
// answers every request with body and status.
func minimaxAgainst(t *testing.T, status int, body string) vision.Recognizer {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)

	recognizer, err := vision.NewMiniMaxRecognizer(server.URL, "test-key", 5*time.Second, appTestLogger())
	if err != nil {
		t.Fatalf("new minimax recognizer: %v", err)
	}

	return recognizer
}

func compatRecognizer() vision.Recognizer {
	return vision.NewOpenAIRecognizer(nil, nil)
}

// The OpenAI-compatible recognizer is always available. MiniMax is
// available only with a key its boot probe did not reject; a rejected key
// does not abort the boot, and a probe that merely fails keeps it.
func TestRecognizerSetAvailability(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		minimax vision.Recognizer
		reason  string
	}{
		"no key":       {reason: minimaxNoKeyReason},
		"rejected key": {minimax: minimaxAgainst(t, http.StatusOK, `{"base_resp":{"status_code":1004,"status_msg":"invalid api key"}}`), reason: minimaxRejectedKeyReason},
		"probe failed": {minimax: minimaxAgainst(t, http.StatusInternalServerError, ``)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			set := newRecognizerSet(context.Background(), compatRecognizer(), tc.minimax, appTestLogger())
			if !set.has(adminconfig.RecognizerOpenAICompat) {
				t.Fatal("the OpenAI-compatible recognizer is always available")
			}
			if got := set.unavailable[adminconfig.RecognizerMiniMaxVLM]; got != tc.reason {
				t.Fatalf("minimax reason = %q, want %q", got, tc.reason)
			}
			if set.has(adminconfig.RecognizerMiniMaxVLM) != (tc.reason == "") {
				t.Fatalf("minimax available = %v, want %v", set.has(adminconfig.RecognizerMiniMaxVLM), tc.reason == "")
			}
			names := make([]string, 0, len(set.available))
			for _, r := range set.available {
				names = append(names, r.Name())
			}
			if (tc.reason == "") != strings.Contains(strings.Join(names, ","), adminconfig.RecognizerMiniMaxVLM) {
				t.Fatalf("available recognizers %v disagree with the reason %q", names, tc.reason)
			}
		})
	}
}

// The admin UI shows each unavailable recognizer with its reason.
func TestRecognizerSetControllerOptions(t *testing.T) {
	t.Parallel()

	set := newRecognizerSet(context.Background(), compatRecognizer(), nil, appTestLogger())
	var opts core.ControllerOptions
	for _, apply := range set.controllerOptions() {
		apply(&opts)
	}
	if got := opts.Unavailable["image_recognizer"][adminconfig.RecognizerMiniMaxVLM]; got != minimaxNoKeyReason {
		t.Fatalf("unavailable reason = %q", got)
	}
	if _, listed := opts.Unavailable["image_recognizer"][adminconfig.RecognizerOpenAICompat]; listed {
		t.Fatal("an available recognizer must stay selectable")
	}
}

// A stored recognizer that is unavailable warns at boot, naming the
// recognizer and the reason; an available one stays quiet.
func TestWarnUnavailableRecognizer(t *testing.T) {
	t.Parallel()

	set := newRecognizerSet(context.Background(), compatRecognizer(), nil, appTestLogger())
	for _, tc := range []struct {
		recognizer string
		warn       bool
	}{
		{adminconfig.RecognizerMiniMaxVLM, true},
		{adminconfig.RecognizerOpenAICompat, false},
	} {
		var logs bytes.Buffer
		runtime := adminconfig.DefaultRuntimeSettings()
		runtime.ImageRecognizer = tc.recognizer
		set.warnIfUnavailable(runtime, slog.New(slog.NewTextHandler(&logs, nil)))

		got := logs.String()
		if tc.warn != strings.Contains(got, "level=WARN") {
			t.Fatalf("%s: warning = %q", tc.recognizer, got)
		}
		if tc.warn && (!strings.Contains(got, "recognizer=minimax_vlm") || !strings.Contains(got, "LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY")) {
			t.Fatalf("the warning must name the recognizer and the reason: %q", got)
		}
	}
}
