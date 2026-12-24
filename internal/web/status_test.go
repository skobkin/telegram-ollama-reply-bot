package web

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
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

// statusTiles returns the summary tiles of the page, each as its markup.
func statusTiles(body string) []string {
	return regexp.MustCompile(`(?s)<li>(?:<a|<div) class="tile.*?</li>`).FindAllString(body, -1)
}

func findTile(body, label string) (string, bool) {
	for _, tile := range statusTiles(body) {
		if strings.Contains(tile, `<span class="tile-label">`+label+`</span>`) {
			return tile, true
		}
	}

	return "", false
}

// requireTile checks that the summary strip has a tile with the label and,
// when given, its big value, its text (the pill or the muted line) and the
// pill state.
func requireTile(t *testing.T, body, label, value, text, state string) {
	t.Helper()

	tile, ok := findTile(body, label)
	if !ok {
		t.Errorf("no %q tile in %v", label, statusTiles(body))

		return
	}

	if value != "" && !strings.Contains(tile, `<span class="tile-value">`+value+`</span>`) {
		t.Errorf("%q tile lacks value %q: %s", label, value, tile)
	}

	if text != "" && !strings.Contains(tile, ">"+text+"</span>") {
		t.Errorf("%q tile lacks text %q: %s", label, text, tile)
	}

	if state != "" && !strings.Contains(tile, `pill pill--`+state+`"`) {
		t.Errorf("%q tile lacks pill state %q: %s", label, state, tile)
	}
}

func requireNoTile(t *testing.T, body string, labels ...string) {
	t.Helper()

	for _, label := range labels {
		if _, ok := findTile(body, label); ok {
			t.Errorf("tile %q must be absent", label)
		}
	}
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
		`id="status-warnings"`, adminconfig.WarningNoChatModel,
	)
	requireTile(t, body, "Access", "Allowlist", "0 chats", "")
	// No chat model, plus the default processing timeout being short of the image generation deadline.
	requireTile(t, body, "Warnings", "", "2 warnings", "warn")
	requireAbsent(t, body, adminconfig.WarningDebugLogging, adminconfig.WarningNoDecisionModel, "Unread environment",
		"Settings could not be read", "Access policy", `id="status-build"`,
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
	requireAbsent(t, body, `id="status-warnings"`, adminconfig.WarningNoChatModel, `id="status-models"`)
	requireNoTile(t, body, "Warnings", "Access", "Web search", "History", "Alerts")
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
	h.set("processing_timeout", "15m")

	body := h.statusBody()
	// No warnings: no banner and no Warnings card, only the "none" pill.
	requireAbsent(t, body, adminconfig.WarningNoChatModel, adminconfig.WarningDebugLogging, adminconfig.WarningNoDecisionModel,
		`id="status-warnings"`, "No global settings warnings")
	requireTile(t, body, "Warnings", "", "none", "ok")

	h.set("log_level", "debug")
	body = h.statusBody()
	requireContains(t, body, `id="status-warnings"`, adminconfig.WarningDebugLogging)
	requireAbsent(t, body, adminconfig.WarningNoChatModel, adminconfig.WarningNoDecisionModel)
	requireTile(t, body, "Warnings", "", "1 warning", "warn")

	h.set("default_interaction_profile", "talk_low")
	body = h.statusBody()
	requireContains(t, body, adminconfig.WarningDebugLogging, adminconfig.WarningNoDecisionModel)
	requireTile(t, body, "Warnings", "", "2 warnings", "warn")
	requireContains(t, body, `href="#status-warnings"`)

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

	requireContains(t, body, "Search providers", `<th scope="col">Order</th>`)
	requireRegexp(t, body, `<th scope="row">Tavily</th>\s*<td class="num">1</td>\s*<td><span class="pill pill--ok">Available</span></td>`)
	// A selected provider the deployment cannot use is a warning, with the reason in muted text.
	requireRegexp(t, body, `<th scope="row">Kagi</th>\s*<td class="num">2</td>\s*<td><span class="pill pill--warn">Unavailable</span> <span class="muted">— no API key is configured</span></td>`)
}

func TestStatusProviderOrderDashAndOffPill(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, func(d *Deps) {
		d.Deployment.MarkUnavailable("search_providers", adminconfig.SearchProviderKagi, "no API key is configured")
	})
	h.set("search_providers", "tavily")

	body := h.statusBody()

	// A provider outside the order shows a dash, never "no"; unavailable and unselected is only "off".
	requireRegexp(t, body, `<th scope="row">Kagi</th>\s*<td class="num">—<span class="visually-hidden">not selected</span></td>\s*<td><span class="pill pill--off">Unavailable</span>`)
	requireAbsent(t, body, "<td>no</td>")
}

func TestStatusSearchTile(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, func(d *Deps) {
		d.Deployment.MarkUnavailable("search_providers", adminconfig.SearchProviderKagi, "no API key is configured")
	})
	h.set("web_search_enabled", "true")
	h.set("search_providers", "tavily")

	body := h.statusBody()
	requireTile(t, body, "Web search", "", "On", "ok")
	requireTile(t, body, "Web search", "", "1 selected, 1 available", "")
	requireContains(t, body, `href="/global/settings#f-search_providers"`, `href="/global/settings#f-web_search_enabled"`)

	h.set("web_search_enabled", "false")
	requireTile(t, h.statusBody(), "Web search", "", "Off", "off")

	// Enabled, but the only selected provider cannot be used: searches would find nothing, so not green.
	h.set("web_search_enabled", "true")
	h.set("search_providers", "kagi")
	stuck := h.statusBody()
	requireTile(t, stuck, "Web search", "", "On", "warn")
	requireTile(t, stuck, "Web search", "", "1 selected, 1 available", "")

	none := newStatusHarness(t, func(d *Deps) { d.Deployment.HideWebSearch = true }).statusBody()
	requireTile(t, none, "Web search", "", "no provider", "off")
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

	// The shortfall alone raises the banner (no global warning is involved) and counts as a warning.
	requireContains(t, body, "Processing timeout 30s is shorter than", "image requests may be declined",
		`href="/global/settings#f-processing_timeout"`, `id="status-warnings"`)
	requireTile(t, body, "Warnings", "", "2 warnings", "warn")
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
	requireAbsent(t, body, `id="status-warnings"`, "Generation model", "Allowlist", "database is closed", "sql:")
	// Degraded strip: the tiles that need settings are absent, the rest stay.
	requireNoTile(t, body, "Warnings", "Access", "Web search")
	requireTile(t, body, "Version", "v1.2.3", "", "")
	requireTile(t, body, "Uptime", "1d 2h 5m", "", "")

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

	requireTile(t, body, "Access", "Allowlist", "2 chats", "")
	requireContains(t, body, `href="/access"`)
	requireAbsent(t, body, "Secret Club", "secretclub", "Alice Example")

	if err := h.svc.SetAccessPolicy(ctx, adminconfig.AccessPolicyAllowAll, testAdminID); err != nil {
		t.Fatalf("policy: %v", err)
	}

	requireTile(t, h.statusBody(), "Access", "Allow all", "2 chats", "")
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

	// The update gate is closed since 03:00: the bot is paused, which wins over the backend state as
	// the text; the history is also unavailable, so the pill is an error and names the state.
	requireTile(t, body, "History", "", "paused", "error")
	requireTile(t, body, "History", "", "remote · unavailable", "")
	requireTile(t, body, "Alerts", "", "1 open", "error")

	history := cardHTML(t, body, "status-history")
	requireContains(t, historyGroup(t, history, "Storage"),
		`Backend</dt><dd>remote</dd>`, `Availability</dt><dd>unavailable</dd>`, `Since</dt><dd>2026-01-02 03:00:00 UTC</dd>`)
	requireContains(t, historyGroup(t, history, "Conversations"), `State</dt><dd>not read: unavailable</dd>`)
	requireContains(t, historyGroup(t, history, "Image cache"), `Entries</dt><dd>3</dd>`, `Size</dt><dd>about 2 KiB</dd>`)
	daemon := historyGroup(t, history, "Daemon")
	requireContains(t, daemon, `State</dt><dd>not read: unavailable</dd>`, `Epoch</dt><dd>abcdef12</dd>`)
	requireAbsent(t, daemon, "Version", "Uptime")
	requireContains(t, historyGroup(t, history, "Incoming updates"),
		`Paused since</dt><dd>2026-01-02 03:00:00 UTC</dd>`, `Pauses</dt><dd>1</dd>`, `Paused in total</dt><dd>4m0s</dd>`,
		`Old messages not answered</dt><dd>9</dd>`)
	requireContains(t, historyGroup(t, history, "Write outbox"), `Waiting</dt><dd>2 (512 B)</dd>`, `Queued</dt><dd>7</dd>`)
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

	requireTile(t, body, "History", "", "ok", "ok")
	requireTile(t, body, "Alerts", "", "0 open", "ok")
	requireRegexp(t, body, `Availability</dt><dd>available</dd>`)
	requireContains(t, historyGroup(t, cardHTML(t, body, "status-history"), "Conversations"),
		`Streams</dt><dd>2</dd>`, `Messages</dt><dd>40</dd>`, `Size</dt><dd>about 3 MiB</dd>`)
	requireContains(t, body, "History storage", "Admin alerts", "No open alerts.")
	requireAbsent(t, body, "<h3>Daemon</h3>", "Pauses", "Write outbox")
}

func TestStatusWithoutLiveStatusLeavesTheBlocksOut(t *testing.T) {
	t.Parallel()

	body := newStatusHarness(t, nil).statusBody()

	requireAbsent(t, body, "History storage", "Admin alerts")
	requireNoTile(t, body, "History", "Alerts")
	// The settings-based tiles are there without a live provider.
	requireTile(t, body, "Warnings", "", "2 warnings", "warn")
}

func TestStatusHistoryAndAlertTilesPerState(t *testing.T) {
	t.Parallel()

	since := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name      string
		history   statistics.HistoryStatus
		alerts    statistics.AlertsStatus
		histText  string
		histState string
		histSub   string
		alertText string
		alertPill string
	}{
		{
			name:     "available, nothing open",
			history:  statistics.HistoryStatus{Backend: "memory", Availability: statistics.AvailabilityStatus{State: "available"}},
			histText: "ok", histState: "ok", alertText: "0 open", alertPill: "ok",
		},
		{
			name: "paused while the gate is closed",
			history: statistics.HistoryStatus{
				Backend: "remote", Availability: statistics.AvailabilityStatus{State: "available"},
				Gate: &statistics.GateTotals{Closures: 1, ClosedSince: since},
			},
			histText: "paused", histState: "warn", alertText: "0 open", alertPill: "ok",
		},
		{
			name:     "an earlier pause that has ended is not a pause",
			history:  statistics.HistoryStatus{Backend: "remote", Availability: statistics.AvailabilityStatus{State: "available"}, Gate: &statistics.GateTotals{Closures: 2}},
			histText: "ok", histState: "ok", alertText: "0 open", alertPill: "ok",
		},
		{
			name:     "unavailable",
			history:  statistics.HistoryStatus{Backend: "remote", Availability: statistics.AvailabilityStatus{State: "unavailable", Since: since}},
			alerts:   statistics.AlertsStatus{Open: []statistics.OpenAlert{{Key: "a", Since: since}, {Key: "b", Since: since, Resolving: true}}},
			histText: "unavailable", histState: "error", alertText: "2 open", alertPill: "error",
		},
		{
			name:     "incompatible",
			history:  statistics.HistoryStatus{Backend: "remote", Availability: statistics.AvailabilityStatus{State: "incompatible"}},
			alerts:   statistics.AlertsStatus{Open: []statistics.OpenAlert{{Key: "a", Since: since, Resolving: true}}},
			histText: "incompatible", histState: "error", alertText: "1 open", alertPill: "warn",
		},
		{
			name: "paused and unavailable is an error that keeps the paused text and names the state",
			history: statistics.HistoryStatus{
				Backend: "remote", Availability: statistics.AvailabilityStatus{State: "unavailable", Since: since},
				Gate: &statistics.GateTotals{Closures: 1, ClosedSince: since},
			},
			histText: "paused", histState: "error", histSub: "remote · unavailable", alertText: "0 open", alertPill: "ok",
		},
		{
			name: "paused and incompatible is an error that keeps the paused text and names the state",
			history: statistics.HistoryStatus{
				Backend: "remote", Availability: statistics.AvailabilityStatus{State: "incompatible"},
				Gate: &statistics.GateTotals{Closures: 1, ClosedSince: since},
			},
			histText: "paused", histState: "error", histSub: "remote · incompatible", alertText: "0 open", alertPill: "ok",
		},
		{
			name:     "an unrecognized state is off, not an error",
			history:  statistics.HistoryStatus{Backend: "remote", Availability: statistics.AvailabilityStatus{State: "starting"}},
			histText: "starting", histState: "off", alertText: "0 open", alertPill: "ok",
		},
		{
			name:     "no state at all is unknown and off",
			history:  statistics.HistoryStatus{Backend: "remote"},
			histText: "unknown", histState: "off", alertText: "0 open", alertPill: "ok",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newStatusHarness(t, func(d *Deps) {
				d.LiveStatus = func(context.Context) statistics.LiveStatus {
					return statistics.LiveStatus{History: &tc.history, Alerts: &tc.alerts}
				}
			})

			body := h.statusBody()

			requireTile(t, body, "History", "", tc.histText, tc.histState)
			requireTile(t, body, "History", "", cmpOr(tc.histSub, tc.history.Backend), "")
			requireTile(t, body, "Alerts", "", tc.alertText, tc.alertPill)
		})
	}
}

func TestStatusLiveTilesAndCardsNeedTheirParts(t *testing.T) {
	t.Parallel()

	// A provider with only the alerts block: no History tile or card.
	h := newStatusHarness(t, func(d *Deps) {
		d.LiveStatus = func(context.Context) statistics.LiveStatus {
			return statistics.LiveStatus{Alerts: &statistics.AlertsStatus{}}
		}
	})

	body := h.statusBody()

	requireNoTile(t, body, "History")
	requireTile(t, body, "Alerts", "", "0 open", "ok")
	requireAbsent(t, body, `id="status-history"`)
}

func TestStatusCardLayout(t *testing.T) {
	t.Parallel()

	since := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	live := func(alerts statistics.AlertsStatus) func(*Deps) {
		return func(d *Deps) {
			d.LiveStatus = func(context.Context) statistics.LiveStatus {
				return statistics.LiveStatus{
					History: &statistics.HistoryStatus{Backend: "memory", Availability: statistics.AvailabilityStatus{State: "available"}},
					Alerts:  &alerts,
				}
			}
		}
	}

	quiet := newStatusHarness(t, live(statistics.AlertsStatus{})).statusBody()

	// Wide cards: web search and history; the alerts card is compact while nothing is open.
	requireRegexp(t, quiet, `<section class="card status card--wide" id="status-search"`)
	requireRegexp(t, quiet, `<section class="card status card--wide" id="status-history"`)
	requireRegexp(t, quiet, `<section class="card status" id="status-alerts"`)
	requireRegexp(t, quiet, `<section class="card status" id="status-models"`)
	requireRegexp(t, quiet, `<section class="card status" id="status-images"`)
	requireContains(t, cardHTML(t, quiet, "status-history"), `<div class="facts-groups">`)
	// Cards live in the grid, the summary strip precedes them, and the retired cards are gone.
	requireRegexp(t, quiet, `(?s)class="tiles".*class="card-grid".*id="status-models"`)
	requireAbsent(t, quiet, "Build</h2>", `id="status-build"`, `id="status-access"`, "<h2 id=\"status-warnings\">")

	open := newStatusHarness(t, live(statistics.AlertsStatus{Open: []statistics.OpenAlert{{Key: "x", Since: since}}})).statusBody()
	requireRegexp(t, open, `<section class="card status card--wide" id="status-alerts"`)
}

func TestStatusEachModelIsInExactlyOneCardAndLinksToItsField(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, nil)
	for field, value := range map[string]string{
		"chat_model": "gen-model", "summarize_model": "sum-model", "systemone_model": "decide-model",
		"image_recognition_model": "vision-model", "image_generation_model": "draw-model",
	} {
		h.set(field, value)
	}

	body := h.statusBody()

	models := cardHTML(t, body, "status-models")
	images := cardHTML(t, body, "status-images")

	for _, field := range []string{"chat_model", "summarize_model", "systemone_model"} {
		requireContains(t, models, `href="/global/settings#f-`+field+`"`)
		requireAbsent(t, images, `#f-`+field+`"`)
	}

	for _, field := range []string{"image_recognition_model", "image_generation_model"} {
		requireContains(t, images, `href="/global/settings#f-`+field+`"`)
		requireAbsent(t, models, `#f-`+field+`"`)
	}

	requireContains(t, models, "gen-model", "sum-model", "decide-model", "(change Generation model)")
	requireContains(t, images, "vision-model", "draw-model", "Recognizer")
	// The pencil is decoration; the link has the accessible text.
	requireContains(t, models, `<span class="edit-mark" aria-hidden="true"> ✎</span>`)
}

// cardHTML returns the markup of the section card with the id.
func cardHTML(t *testing.T, body, id string) string {
	t.Helper()

	m := regexp.MustCompile(`(?s)<section [^>]*id="` + id + `".*?</section>`).FindString(body)
	if m == "" {
		t.Fatalf("no card %q", id)
	}

	return m
}

func TestStatusVersionTileCarriesTheApplicationName(t *testing.T) {
	t.Parallel()

	body := newStatusHarness(t, nil).statusBody()

	requireTile(t, body, "Version", "v1.2.3", "test-bot", "")
	requireContains(t, body, `title="test-bot v1.2.3"`)
}

func TestStatusOmitsTheUptimeTileWhenTheStartIsUnknown(t *testing.T) {
	t.Parallel()

	body := newStatusHarness(t, func(d *Deps) { d.StartedAt = time.Time{} }).statusBody()

	requireNoTile(t, body, "Uptime")
	requireTile(t, body, "Version", "v1.2.3", "", "")
}

func TestStatusBannerListsWarningsAndShortfallTogether(t *testing.T) {
	t.Parallel()

	h := newStatusHarness(t, nil)
	h.set("processing_timeout", "30s")

	body := h.statusBody()

	banner := cardHTML(t, body, "status-warnings")
	requireContains(t, banner, adminconfig.WarningNoChatModel, "Processing timeout 30s is shorter than", "Raise the processing timeout")
	// The banner sits directly under the strip, before the cards.
	requireRegexp(t, body, `(?s)class="tiles".*id="status-warnings".*class="card-grid"`)
	// The shortfall line is no longer part of the Images card.
	requireAbsent(t, cardHTML(t, body, "status-images"), "Processing timeout", "Raise the processing timeout")
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

// TestStatusAnswersWhilePausedAndShowsOnlyErrorKinds: the page is not a
// Telegram update, so it renders with the update gate closed and the history
// unavailable, and the unread stores show their error kind only.
func TestStatusAnswersWhilePausedAndShowsOnlyErrorKinds(t *testing.T) {
	t.Parallel()

	since := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	h := newStatusHarness(t, func(d *Deps) {
		d.LiveStatus = func(context.Context) statistics.LiveStatus {
			return statistics.LiveStatus{
				History: &statistics.HistoryStatus{
					Backend:            "remote",
					Availability:       statistics.AvailabilityStatus{State: "unavailable", Since: since},
					ConversationsError: "timeout",
					ImageCacheError:    "unavailable",
					Gate:               &statistics.GateTotals{Closures: 1, ClosedSince: since},
				},
				Alerts: &statistics.AlertsStatus{},
			}
		}
	})

	body := h.statusBody()

	requireTile(t, body, "History", "", "paused", "error")
	requireTile(t, body, "History", "", "remote · unavailable", "")

	history := cardHTML(t, body, "status-history")
	requireContains(t, historyGroup(t, history, "Conversations"), `State</dt><dd>not read: timeout</dd>`)
	requireContains(t, historyGroup(t, history, "Image cache"), `State</dt><dd>not read: unavailable</dd>`)
	requireContains(t, historyGroup(t, history, "Incoming updates"), `Paused since</dt><dd>2026-01-02 03:00:00 UTC</dd>`)
}

// TestStatusAssetGuards pins small asset rules: the cards of a row always fill
// it and never get wider than a narrow viewport, and the scrollspy page-bottom
// rule does not fire on a page that does not scroll.
func TestStatusAssetGuards(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("ui/static/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}

	requireContains(t, string(css),
		".card-grid { display: flex; flex-wrap: wrap;",
		".card-grid > .card { flex: 1 1 min(20rem, 100%);",
		".card-grid > .card--wide { flex-basis: 100%; }")

	js, err := os.ReadFile("ui/static/app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}

	requireContains(t, string(js), "doc.scrollHeight > window.innerHeight && window.innerHeight + window.scrollY >= doc.scrollHeight - 2")
}
