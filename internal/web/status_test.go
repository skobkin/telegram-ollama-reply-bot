package web

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/persistence/sqlite"
	"telegram-ollama-reply-bot/internal/statistics"
)

// statusHarness is a harness whose server reads a real (temporary) settings
// store, as the status page does in production.
type statusHarness struct {
	*harness
	svc   *adminconfig.Service
	store *sqlite.Store
}

func newStatusHarness(t *testing.T, mutate func(*Deps)) *statusHarness {
	t.Helper()

	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "bot.sqlite"),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() { _ = store.Close() })

	svc := adminconfig.NewService(store, nil, nil)
	auth := &fakeAuth{userID: testAdminID}
	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}

	deps := Deps{
		Admin:     svc,
		AdminIDs:  []int64{testAdminID},
		BuildInfo: BuildInfo{AppName: "test-bot", Version: "v1.2.3"},
		StartedAt: clock.now().Add(-(26*time.Hour + 5*time.Minute + 9*time.Second)),
		Now:       clock.now,
	}
	if mutate != nil {
		mutate(&deps)
	}

	srv, err := newServer(deps, Options{PublicURL: testPublicURL, Auth: auth})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}

	return &statusHarness{harness: &harness{t: t, srv: srv, auth: auth, clock: clock}, svc: svc, store: store}
}

func (h *statusHarness) set(field, value string) {
	h.t.Helper()

	if err := h.svc.SetGlobalSetting(context.Background(), field, value, testAdminID); err != nil {
		h.t.Fatalf("set %s: %v", field, err)
	}
}

func (h *statusHarness) statusBody() string {
	h.t.Helper()

	rec := h.get("/status", withCookies(h.signIn()))
	if rec.Code != http.StatusOK {
		h.t.Fatalf("GET /status = %d: %s", rec.Code, rec.Body.String())
	}

	return rec.Body.String()
}

// requireRegexp checks the body against a pattern, for markup that spans lines.
func requireRegexp(t *testing.T, body, pattern string) {
	t.Helper()

	if !regexp.MustCompile(pattern).MatchString(body) {
		t.Errorf("page does not match %q", pattern)
	}
}

func requireContains(t *testing.T, body string, wants ...string) {
	t.Helper()

	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func requireAbsent(t *testing.T, body string, unwanted ...string) {
	t.Helper()

	for _, no := range unwanted {
		if strings.Contains(body, no) {
			t.Errorf("page must not contain %q", no)
		}
	}
}

func TestStatusRendersWithEmptyStore(t *testing.T) {
	t.Parallel()

	body := newStatusHarness(t, nil).statusBody()

	requireContains(t, body,
		"test-bot", "v1.2.3",
		"1d 2h 5m", // 26h5m9s of uptime
		"Generation model", "none selected",
		"Summarize model", "Image recognition model", "Image generation model", "System One decision model",
		"Images", "OpenAI-compatible, main connector, no model selected",
		"Global settings warnings",
		adminconfig.WarningNoChatModel,
	)
	requireRegexp(t, body, `Access policy</dt><dd>Allowlist</dd>`)
	requireRegexp(t, body, `Allowlist</dt><dd>0 chats</dd>`)
	requireAbsent(t, body, adminconfig.WarningDebugLogging, adminconfig.WarningNoDecisionModel, "Unread environment",
		"Settings could not be read",
		// Telegram wording and navigation hints stay in Telegram.
		"🔎", "💬", "Replies & history")
}

func TestStatusWithoutSettingsServiceStillShowsBuild(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	rec := h.get("/status", withCookies(h.signIn()))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /status = %d", rec.Code)
	}

	body := rec.Body.String()

	requireContains(t, body, "test-bot", "v1.2.3")
	requireAbsent(t, body, "Global settings warnings", adminconfig.WarningNoChatModel)
}

func TestStatusShowsSelectedModels(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, nil)
	h.set("chat_model", "gen-model")
	h.set("summarize_model", "sum-model")
	h.set("image_recognition_model", "vision-model")
	h.set("image_generation_model", "draw-model")
	h.set("systemone_model", "decide-model")

	body := h.statusBody()

	requireContains(t, body, "gen-model", "sum-model", "vision-model", "draw-model", "decide-model")
	requireAbsent(t, body, adminconfig.WarningNoChatModel)
}

func TestStatusWarningsAppearOnlyWhenTheirConditionHolds(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, nil)
	h.set("chat_model", "gen-model")
	h.set("default_interaction_profile", "non_interactive")
	h.set("log_level", "info")

	body := h.statusBody()
	requireAbsent(t, body, adminconfig.WarningNoChatModel, adminconfig.WarningDebugLogging, adminconfig.WarningNoDecisionModel,
		"Global settings warnings")
	requireContains(t, body, "No global settings warnings")

	h.set("log_level", "debug")
	body = h.statusBody()
	requireContains(t, body, "Global settings warnings", adminconfig.WarningDebugLogging)
	requireAbsent(t, body, adminconfig.WarningNoChatModel, adminconfig.WarningNoDecisionModel)

	h.set("default_interaction_profile", "talk_low")
	body = h.statusBody()
	requireContains(t, body, adminconfig.WarningDebugLogging, adminconfig.WarningNoDecisionModel)

	h.set("systemone_model", "decide-model")
	body = h.statusBody()
	requireAbsent(t, body, adminconfig.WarningNoDecisionModel)
}

func TestStatusListsUnreadEnvNamesNeverValues(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, func(d *Deps) {
		d.UnreadEnv = []string{"OLD_SETTING", "RETIRED_TOKEN=s3cr3t-value"}
	})

	body := h.statusBody()

	requireContains(t, body, "Unread environment variables", "OLD_SETTING", "RETIRED_TOKEN")
	requireAbsent(t, body, "s3cr3t-value")
}

func TestStatusShowsSearchProvidersWithUnavailableReasons(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, func(d *Deps) {
		d.Deployment.MarkUnavailable("search_providers", adminconfig.SearchProviderKagi, "no API key is configured")
	})
	h.set("search_providers", "tavily,kagi")

	body := h.statusBody()

	requireContains(t, body, "Search providers")
	requireRegexp(t, body, `<th scope="row">Tavily</th>\s*<td>#1</td>\s*<td>Available</td>`)
	requireRegexp(t, body, `<th scope="row">Kagi</th>\s*<td>#2</td>\s*<td>Unavailable: no API key is configured</td>`)
}

func TestStatusNoSearchBackendsConfigured(t *testing.T) {
	t.Parallel()

	body := newStatusHarness(t, func(d *Deps) { d.Deployment.HideWebSearch = true }).statusBody()

	requireContains(t, body, "No search provider is configured")
}

func TestStatusShowsRecognizerState(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, func(d *Deps) {
		d.Deployment.MarkUnavailable("image_recognizer", adminconfig.RecognizerMiniMaxVLM, "no MiniMax key is configured")
	})
	h.set("image_recognizer", adminconfig.RecognizerMiniMaxVLM)

	body := h.statusBody()

	requireContains(t, body, "MiniMax VLM is selected, but no MiniMax key is configured: image recognition is off.")
}

func TestStatusWordsRecognizerFromChatModelAndDedicatedEndpoint(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, func(d *Deps) { d.Deployment.ImageRecognitionEndpoint = "dedicated endpoint" })
	h.set("chat_model", "gen-model")

	requireContains(t, h.statusBody(), "OpenAI-compatible, dedicated endpoint, model gen-model (the chat model)")
}

func TestStatusShowsImageGenerationDeadlineShortfall(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, nil)
	h.set("processing_timeout", "30s")

	body := h.statusBody()

	requireContains(t, body, "Processing timeout 30s is shorter than", "image requests may be declined",
		`href="/global/settings#f-processing_timeout"`)
	requireAbsent(t, body, "Replies & history")

	h.set("processing_timeout", "15m")
	requireAbsent(t, h.statusBody(), "image requests may be declined")

	hidden := newStatusHarness(t, func(d *Deps) { d.Deployment.HideImageGeneration = true })
	hidden.set("processing_timeout", "30s")
	requireAbsent(t, hidden.statusBody(), "image requests may be declined")
}

func TestStatusDegradesWhenSettingsCannotBeRead(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	h := newStatusHarness(t, func(d *Deps) {
		d.UnreadEnv = []string{"OLD_SETTING"}
		d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	})

	if err := h.store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	rec := h.get("/status", withCookies(h.signIn()))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /status = %d: %s", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()

	requireContains(t, body, "Settings could not be read", "test-bot", "v1.2.3", "1d 2h 5m", "OLD_SETTING")
	requireAbsent(t, body, "Global settings warnings", "Generation model", "Access policy", "database is closed", "sql:")

	if !strings.Contains(logs.String(), "could not read settings") {
		t.Errorf("read failure not logged: %s", logs.String())
	}
}

func TestStatusShowsAccessSummaryWithoutChatNames(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, nil)
	ctx := context.Background()

	for _, chatID := range []int64{-1001, -1002} {
		if err := h.svc.RegisterChat(ctx, adminconfig.ChatCatalogEntry{
			ChatID: chatID, ChatType: "supergroup", Title: "Secret Club", Username: "secretclub", DisplayName: "Alice Example",
		}); err != nil {
			t.Fatalf("register chat: %v", err)
		}

		if err := h.svc.SetAllowlist(ctx, chatID, true, testAdminID); err != nil {
			t.Fatalf("allowlist: %v", err)
		}
	}

	body := h.statusBody()

	requireContains(t, body, "2 chats")
	requireAbsent(t, body, "Secret Club", "secretclub", "Alice Example")

	if err := h.svc.SetAccessPolicy(ctx, adminconfig.AccessPolicyAllowAll, testAdminID); err != nil {
		t.Fatalf("policy: %v", err)
	}

	requireContains(t, h.statusBody(), "Allow all")
}

func TestFormatUptime(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{0, "less than a minute"},
		{59 * time.Second, "less than a minute"},
		{time.Minute, "1m"},
		{3*time.Hour + 20*time.Minute, "3h 20m"},
		{26*time.Hour + 5*time.Minute, "1d 2h 5m"},
		{48 * time.Hour, "2d"},
		{-time.Hour, "less than a minute"},
	} {
		if got := formatUptime(tc.in); got != tc.want {
			t.Errorf("formatUptime(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStatusShowsTheLiveHistoryAndAlertsBlocks(t *testing.T) {
	t.Parallel()

	since := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	h := newStatusHarness(t, func(d *Deps) {
		d.LiveStatus = func(context.Context) statistics.LiveStatus {
			return statistics.LiveStatus{
				History: &statistics.HistoryStatus{
					Backend:            "remote",
					Availability:       statistics.AvailabilityStatus{State: "unavailable", Since: since},
					ConversationsError: "unavailable",
					ImageCache:         &statistics.ImageCacheTotals{Entries: 3, ApproxBytes: 2048, Hits: 5, Misses: 1},
					Daemon:             &statistics.DaemonStatus{Error: "unavailable", Epoch: "abcdef12", EpochChanges: 2},
					Gate:               &statistics.GateTotals{Closures: 1, ClosedTotal: "4m0s", ClosedSince: since},
					Outbox:             &statistics.OutboxTotals{Depth: 2, Bytes: 512, Queued: 7, Flushed: 5},
					OldMessagesSkipped: 9,
				},
				Alerts: &statistics.AlertsStatus{
					Open:   []statistics.OpenAlert{{Key: "historyd.unavailable", Since: since, Notified: true}},
					Raised: 1,
					Sent:   2,
				},
			}
		}
	})

	body := h.statusBody()

	requireRegexp(t, body, `Backend</dt><dd>remote</dd>`)
	requireRegexp(t, body, `Availability</dt><dd>unavailable since 2026-01-02 03:00:00 UTC</dd>`)
	requireRegexp(t, body, `Conversations</dt><dd>not read: unavailable</dd>`)
	requireRegexp(t, body, `Image cache</dt><dd>3 entries, about 2 KiB; 5 hits, 1 misses, 0 evictions</dd>`)
	requireRegexp(t, body, `Daemon</dt><dd>not read: unavailable</dd>`)
	requireRegexp(t, body, `Daemon epoch</dt><dd>abcdef12</dd>`)
	requireRegexp(t, body, `Pauses</dt><dd>1, 4m0s in total; paused since 2026-01-02 03:00:00 UTC</dd>`)
	requireRegexp(t, body, `Write outbox</dt><dd>2 waiting \(512 B\); 7 queued, 5 flushed, 0 dropped, 0 lost</dd>`)
	requireRegexp(t, body, `Old messages not answered</dt><dd>9</dd>`)
	requireRegexp(t, body, `<code>historyd.unavailable</code></th><td>2026-01-02 03:00:00 UTC</td><td>yes</td><td>open</td>`)
	requireRegexp(t, body, `Messages sent</dt><dd>2</dd>`)
}

func TestStatusLiveBlocksForTheMemoryBackend(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, func(d *Deps) {
		d.LiveStatus = func(context.Context) statistics.LiveStatus {
			return statistics.LiveStatus{
				History: &statistics.HistoryStatus{
					Backend:       "memory",
					Availability:  statistics.AvailabilityStatus{State: "available"},
					Conversations: &statistics.ConversationTotals{Streams: 2, Messages: 40, ApproxBytes: 3 << 20},
					ImageCache:    &statistics.ImageCacheTotals{},
				},
				Alerts: &statistics.AlertsStatus{},
			}
		}
	})

	body := h.statusBody()

	requireRegexp(t, body, `Availability</dt><dd>available</dd>`)
	requireRegexp(t, body, `Conversations</dt><dd>2 streams, 40 messages, about 3 MiB</dd>`)
	requireContains(t, body, "History storage", "Admin alerts", "No open alerts.")
	requireAbsent(t, body, "Daemon epoch", "Pauses", "Write outbox")
}

func TestStatusWithoutLiveStatusLeavesTheBlocksOut(t *testing.T) {
	t.Parallel()

	body := newStatusHarness(t, nil).statusBody()

	requireAbsent(t, body, "History storage", "Admin alerts")
}
