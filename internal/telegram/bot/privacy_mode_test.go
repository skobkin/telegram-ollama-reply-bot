package bot

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/interactivity"

	tg "github.com/mymmrac/telego"
)

// settingsAPI is a Bot API that records setMySettings calls.
type settingsAPI struct {
	mu     sync.Mutex
	bodies []string
	reject bool
	// noError answers JSON carrying neither a result nor an API error.
	noError bool
}

func newPrivacyTestBot(t *testing.T, enforce, reject bool) (*Bot, *settingsAPI, *strings.Builder) {
	t.Helper()

	recorder := &settingsAPI{reject: reject}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/setMySettings") {
			t.Errorf("unexpected request %s", r.URL.Path[strings.LastIndex(r.URL.Path, "/"):])
		}
		body, _ := io.ReadAll(r.Body)
		recorder.mu.Lock()
		defer recorder.mu.Unlock()
		recorder.bodies = append(recorder.bodies, string(body))
		if recorder.noError {
			_, _ = io.WriteString(w, `{}`)

			return
		}
		if recorder.reject {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request"}`)

			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(server.Close)

	api, err := tg.NewBot("1:"+strings.Repeat("A", 35), tg.WithAPIServer(server.URL), tg.WithDiscardLogger())
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}
	logs := &strings.Builder{}

	return &Bot{
		ctx:    context.Background(),
		api:    api,
		logger: slog.New(slog.NewTextHandler(logs, nil)),
		cfg:    config.BotConfig{Telegram: config.TelegramConfig{ReadAllGroupMessages: enforce}},
	}, recorder, logs
}

func TestEnforceReadingAllGroupMessages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		enforce bool
		reject  bool
		current bool
		calls   int
		want    bool
	}{
		{name: "turns privacy mode off", enforce: true, calls: 1, want: true},
		{name: "already off", enforce: true, current: true, want: true},
		{name: "not asked to", current: false},
		{name: "telegram refuses", enforce: true, reject: true, calls: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			b, api, logs := newPrivacyTestBot(t, tc.enforce, tc.reject)
			b.SetIdentity(&tg.BotFullInfo{ID: 999, CanReadAllGroupMessages: tc.current})

			b.enforceBotSettings(context.Background())

			if got := b.identity().CanReadAllGroupMessages; got != tc.want {
				t.Fatalf("CanReadAllGroupMessages = %v, want %v", got, tc.want)
			}
			if len(api.bodies) != tc.calls {
				t.Fatalf("setMySettings calls = %d, want %d", len(api.bodies), tc.calls)
			}
			if tc.calls > 0 && strings.TrimSpace(api.bodies[0]) != `{"can_read_all_group_messages":true}` {
				t.Fatalf("setMySettings body = %s, nothing else may be changed", api.bodies[0])
			}
			if strings.Contains(logs.String(), strings.Repeat("A", 35)) {
				t.Fatalf("log leaks the token: %q", logs.String())
			}
			if tc.reject && (!strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "error_code=400")) {
				t.Fatalf("a refusal must be logged: %q", logs.String())
			}
		})
	}
}

// An intercepting proxy may answer JSON that carries no API error at all.
func TestEnforceBotSettingsSurvivesAnswerWithoutError(t *testing.T) {
	t.Parallel()

	b, api, logs := newPrivacyTestBot(t, true, false)
	api.noError = true
	b.SetIdentity(&tg.BotFullInfo{ID: 999})

	b.enforceBotSettings(context.Background())

	if b.identity().CanReadAllGroupMessages {
		t.Fatal("privacy mode must stay recorded as on")
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("the failure must be logged: %q", logs.String())
	}
}

func TestPrivacyModeBlocksParticipation(t *testing.T) {
	t.Parallel()

	const (
		customLively adminconfig.InteractionProfile = "custom:aaaaaaaa"
		customInert  adminconfig.InteractionProfile = "custom:bbbbbbbb"
	)
	customProfiles := map[adminconfig.InteractionProfile]interactivity.Profile{
		customLively: {ID: customLively, DisplayName: "Lively", Enabled: true, AllowReact: true},
		customInert:  {ID: customInert, DisplayName: "Inert"},
	}

	tests := []struct {
		name       string
		readsAll   bool
		profile    adminconfig.InteractionProfile
		mode       adminconfig.InteractivityMode
		model      string
		needsModel bool
		unwired    bool
		custom     map[adminconfig.InteractionProfile]interactivity.Profile
		want       bool
	}{
		{name: "participation configured", profile: adminconfig.ProfileTalkLow, mode: adminconfig.InteractivityMentionsOnly, want: true},
		{name: "bot already reads everything", readsAll: true, profile: adminconfig.ProfileTalkLow, mode: adminconfig.InteractivityMentionsOnly},
		{name: "non-interactive profile", mode: adminconfig.InteractivityMentionsReplies},
		{name: "disabled mode", profile: adminconfig.ProfileTalkLow, mode: adminconfig.InteractivityDisabled},
		{name: "no decision model", profile: adminconfig.ProfileTalkLow, mode: adminconfig.InteractivityMentionsOnly, needsModel: true},
		{name: "decision model selected", profile: adminconfig.ProfileTalkLow, mode: adminconfig.InteractivityMentionsOnly, needsModel: true, model: "d1", want: true},
		{name: "no decision backend", profile: adminconfig.ProfileTalkLow, mode: adminconfig.InteractivityMentionsOnly, unwired: true},
		{name: "custom profile with an action on", profile: customLively, mode: adminconfig.InteractivityMentionsOnly, custom: customProfiles, want: true},
		{name: "custom profile with both actions off", profile: customInert, mode: adminconfig.InteractivityMentionsOnly, custom: customProfiles},
		{name: "custom profile the catalog does not know", profile: "custom:00000000", mode: adminconfig.InteractivityMentionsOnly, custom: customProfiles},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newProactiveTestBot(t, func(store *adminStoreStub) {
				store.DefaultInteractionProfile = tc.profile
				store.DefaultInteractivityMode = tc.mode
				store.SystemOneModel = tc.model
			})
			if tc.custom != nil {
				p.bot.SetProfileLookup(func(id adminconfig.InteractionProfile) (interactivity.Profile, bool) {
					if profile, ok := tc.custom[id]; ok {
						return profile, true
					}

					return interactivity.ProfileByID(id)
				})
			}
			if !tc.unwired {
				p.wireFakeEngine(t)
			}
			if tc.needsModel {
				p.bot.RequireDecisionModelForParticipation()
			}
			p.bot.SetIdentity(&tg.BotFullInfo{ID: 999, CanReadAllGroupMessages: tc.readsAll})

			if got := p.bot.PrivacyModeBlocksParticipation(context.Background()); got != tc.want {
				t.Fatalf("PrivacyModeBlocksParticipation() = %v, want %v", got, tc.want)
			}
		})
	}
}
