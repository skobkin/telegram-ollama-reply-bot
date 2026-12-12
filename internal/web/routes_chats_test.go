package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	xhtml "golang.org/x/net/html"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

const (
	groupChatID   = int64(-1001000000001)
	superChatID   = int64(-1001000000002)
	privateChatID = int64(4242)
)

// newChatEnv is a settings env with three known chats.
func newChatEnv(t *testing.T) *settingsEnv { return newChatEnvWith(t, nil) }

// newChatEnvWith is newChatEnv with the server's dependencies adjusted.
func newChatEnvWith(t *testing.T, mutate func(*Deps)) *settingsEnv {
	t.Helper()

	env := newSettingsEnv(t, mutate)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	for i, entry := range []adminconfig.ChatCatalogEntry{
		{ChatID: groupChatID, ChatType: "group", Title: "Gophers Club"},
		{ChatID: superChatID, ChatType: "supergroup", Title: "Rustaceans", Username: "rusty"},
		{ChatID: privateChatID, ChatType: "private", DisplayName: "Alice Smith"},
	} {
		entry.FirstSeenAt = now
		entry.LastSeenAt = now.Add(time.Duration(-i) * time.Hour)

		if err := env.service.RegisterChat(context.Background(), entry); err != nil {
			t.Fatalf("register chat: %v", err)
		}
	}

	return env
}

func (e *settingsEnv) getPage(path string) *httpRecorder {
	e.t.Helper()

	return e.get(path, withCookies(e.session))
}

func (e *settingsEnv) setChat(chatID int64, field, value string) {
	e.t.Helper()

	if err := e.service.SetChatSetting(context.Background(), chatID, field, value, testAdminID); err != nil {
		e.t.Fatalf("set %s: %v", field, err)
	}
}

func (e *settingsEnv) groupChat() adminconfig.ChatSettings {
	e.t.Helper()

	settings, _, err := e.store.GetChatSettings(context.Background(), groupChatID)
	if err != nil {
		e.t.Fatalf("read chat settings: %v", err)
	}

	return settings
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

// elementByID returns the text of the element with the given id.
func elementByID(t *testing.T, body, id string) (text string, found bool) {
	t.Helper()

	doc, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse page: %v", err)
	}

	walk(doc, func(n *xhtml.Node) {
		if !found && n.Type == xhtml.ElementNode && attr(n, "id") == id {
			text, found = textOf(n), true
		}
	})

	return text, found
}

func TestChatListShowsKnownChatsWithAccessState(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	if err := env.service.SetAllowlist(context.Background(), groupChatID, true, testAdminID); err != nil {
		t.Fatal(err)
	}

	rec := env.getPage("/chats")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{"Gophers Club", "Rustaceans", "Alice Smith", `href="/chats/-1001000000001"`, "allowlisted", "blocked (allowlist policy)"} {
		if !strings.Contains(body, want) {
			t.Errorf("chat list lacks %q", want)
		}
	}
}

func TestChatListFiltersByTypeAndSearch(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	cases := []struct {
		query         string
		want, notWant []string
	}{
		{"?type=groups", []string{"Gophers Club", "Rustaceans"}, []string{"Alice Smith"}},
		{"?type=private", []string{"Alice Smith"}, []string{"Gophers Club", "Rustaceans"}},
		{"?q=gopher", []string{"Gophers Club"}, []string{"Rustaceans", "Alice Smith"}},
		{"?q=%40rusty", []string{"Rustaceans"}, []string{"Gophers Club", "Alice Smith"}},
		{"?q=4242", []string{"Alice Smith"}, []string{"Gophers Club"}},
		{"?q=nothing-matches", []string{"No chats match"}, []string{"Gophers Club"}},
		{"?type=bogus", []string{"Gophers Club", "Alice Smith"}, nil},
	}

	for _, tc := range cases {
		rec := env.getPage("/chats" + tc.query)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", tc.query, rec.Code)
		}

		body := rec.Body.String()

		for _, want := range tc.want {
			if !strings.Contains(body, want) {
				t.Errorf("%s: page lacks %q", tc.query, want)
			}
		}

		for _, bad := range tc.notWant {
			if strings.Contains(body, bad) {
				t.Errorf("%s: page shows %q", tc.query, bad)
			}
		}
	}
}

func TestChatListPaginates(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	for i := range chatsPerPage + 5 {
		entry := adminconfig.ChatCatalogEntry{ChatID: int64(-5000 - i), ChatType: "group", Title: "Chat number " + itoa(int64(i)), LastSeenAt: time.Unix(int64(1000-i), 0)}
		if err := env.service.RegisterChat(context.Background(), entry); err != nil {
			t.Fatal(err)
		}
	}

	first := env.getPage("/chats").Body.String()
	if !strings.Contains(first, `page=2`) || strings.Contains(first, "Chat number "+itoa(int64(chatsPerPage))+"<") {
		t.Errorf("first page does not paginate")
	}

	second := env.getPage("/chats?page=2&type=groups").Body.String()
	if !strings.Contains(second, "Chat number "+itoa(int64(chatsPerPage))) || !strings.Contains(second, `type=groups`) {
		t.Errorf("second page lacks the next chats or drops the filter")
	}
}

func TestChatPagesRequireSignIn(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	for _, path := range []string{"/chats", "/chats/overrides", "/chats/-1001000000001", "/chats/-1001000000001/settings", "/access"} {
		if rec := env.get(path); rec.Code != http.StatusSeeOther {
			t.Errorf("anonymous GET %s = %d, want redirect to sign-in", path, rec.Code)
		}
	}
}

func TestChatPagesRefuseNonCanonicalChatIDs(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	for _, id := range []string{"0", "abc", "007", "+5", "1.5", "99999999999999999999"} {
		for _, rest := range []string{"", "/settings", "/reset/settings"} {
			if rec := env.getPage("/chats/" + id + rest); rec.Code != http.StatusNotFound {
				t.Errorf("GET /chats/%s%s = %d, want 404", id, rest, rec.Code)
			}
		}
	}
}

func TestChatHubShowsStateOverridesAndLinks(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "language", "French")
	env.setChat(groupChatID, "interactivity_mode", string(adminconfig.InteractivityMentionsOnly))

	if err := env.service.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, groupChatID, "Chat text.", testAdminID); err != nil {
		t.Fatal(err)
	}

	rec := env.getPage("/chats/-1001000000001")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{
		"Gophers Club", "group", "blocked (allowlist policy)",
		`href="/chats/-1001000000001/settings"`, `href="/chats/-1001000000001/prompts"`,
		"Language", "Interactivity mode", "Chat",
		`href="/chats/-1001000000001/reset/settings"`, `href="/chats/-1001000000001/reset/all"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("hub lacks %q", want)
		}
	}

	// A chat without overrides has nothing to reset.
	clean := env.getPage("/chats/4242").Body.String()
	if !strings.Contains(clean, "everything is inherited") || strings.Contains(clean, "/reset/") {
		t.Errorf("clean chat hub offers resets or hides that it inherits everything")
	}
}

func TestChatHubOfAnUnseenChatStillWorks(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	rec := env.getPage("/chats/-777")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "chat -777") {
		t.Fatalf("status %d, body %.300s", rec.Code, rec.Body.String())
	}
}

func TestChatHubShowsAccessActions(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	body := env.getPage("/chats/-1001000000001").Body.String()
	if !strings.Contains(body, `action="/access/allowlist"`) || !strings.Contains(body, `value="add"`) {
		t.Errorf("hub of a non-listed chat does not offer the allowlist add")
	}

	if err := env.service.SetAllowlist(context.Background(), groupChatID, true, testAdminID); err != nil {
		t.Fatal(err)
	}

	body = env.getPage("/chats/-1001000000001").Body.String()
	if !strings.Contains(body, `href="/access/remove/-1001000000001?return=chat"`) {
		t.Errorf("hub of a listed chat does not link to the removal confirmation")
	}
}

func TestResetNeedsConfirmationAndKeepsPrompts(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	ctx := context.Background()
	env.setChat(groupChatID, "language", "French")
	env.setChat(groupChatID, "decision_instructions", "Be quiet.")

	if err := env.service.SetPrompt(ctx, adminconfig.PromptFeatureChat, groupChatID, "Chat text.", testAdminID); err != nil {
		t.Fatal(err)
	}

	path := "/chats/-1001000000001/reset/settings"

	// The GET is the confirmation: it names what goes and what stays, and
	// changes nothing.
	confirm := env.getPage(path)
	if confirm.Code != http.StatusOK {
		t.Fatalf("confirmation status = %d", confirm.Code)
	}

	for _, want := range []string{"Language", "Chat", "Decision instructions", "Kept", `method="post"`, `name="confirm"`} {
		if !strings.Contains(confirm.Body.String(), want) {
			t.Errorf("confirmation lacks %q", want)
		}
	}

	if env.groupChat().Language != "French" {
		t.Fatalf("the confirmation page changed something")
	}

	// A POST that did not come from the confirmation changes nothing.
	rec := env.postForm(path, url.Values{})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != path {
		t.Fatalf("unconfirmed POST = %d to %q, want redirect to the confirmation", rec.Code, rec.Header().Get("Location"))
	}

	if env.groupChat().Language != "French" {
		t.Fatalf("an unconfirmed reset changed the chat")
	}

	rec = env.postForm(path, url.Values{"confirm": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("confirmed POST = %d", rec.Code)
	}

	got := env.groupChat()
	if got.Language != "" {
		t.Errorf("language override survived the reset")
	}

	if got.DecisionInstructions != "Be quiet." {
		t.Errorf("the reset removed the decision instructions: %q", got.DecisionInstructions)
	}

	if _, source, err := env.service.ActivePrompt(ctx, adminconfig.PromptFeatureChat, groupChatID); err != nil || source != adminconfig.PromptSourceChat {
		t.Errorf("the settings reset removed the chat prompt (source %q, err %v)", source, err)
	}

	if !strings.Contains(env.getPage("/chats/-1001000000001").Body.String(), "Prompts kept") {
		t.Errorf("no confirmation flash")
	}
}

func TestResetAllRemovesSettingsInstructionsAndPrompts(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	ctx := context.Background()
	env.setChat(groupChatID, "language", "French")
	env.setChat(groupChatID, "decision_instructions", "Be quiet.")

	if err := env.service.SetPrompt(ctx, adminconfig.PromptFeatureChat, groupChatID, "Chat text.", testAdminID); err != nil {
		t.Fatal(err)
	}

	path := "/chats/-1001000000001/reset/all"

	if rec := env.postForm(path, url.Values{}); env.groupChat().Language == "" || rec.Code != http.StatusSeeOther {
		t.Fatalf("unconfirmed reset changed the chat (status %d)", rec.Code)
	}

	if rec := env.postForm(path, url.Values{"confirm": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("confirmed POST = %d", rec.Code)
	}

	got := env.groupChat()
	if got.Language != "" || got.DecisionInstructions != "" {
		t.Errorf("overrides survived: %+v", got)
	}

	if _, source, _ := env.service.ActivePrompt(ctx, adminconfig.PromptFeatureChat, groupChatID); source == adminconfig.PromptSourceChat {
		t.Errorf("the chat prompt survived the full reset")
	}
}

func TestResetWithNothingToResetGoesBack(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	rec := env.getPage("/chats/4242/reset/all")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/chats/4242" {
		t.Fatalf("status %d location %q", rec.Code, rec.Header().Get("Location"))
	}

	if !strings.Contains(env.getPage("/chats/4242").Body.String(), "Nothing to reset") {
		t.Errorf("no flash")
	}

	if rec := env.getPage("/chats/4242/reset/bogus"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown reset kind = %d, want 404", rec.Code)
	}
}

func TestChatPostsNeedCSRFAndSameOrigin(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	env.setChat(groupChatID, "language", "French")

	paths := []string{
		"/chats/-1001000000001/settings/review", "/chats/-1001000000001/settings/save", "/chats/-1001000000001/settings/edit",
		"/chats/-1001000000001/reset/settings", "/chats/-1001000000001/reset/all",
		"/access/policy", "/access/allowlist",
	}

	for _, path := range paths {
		form := url.Values{"confirm": {"1"}, "policy": {"allow_all"}, "chat": {"4242"}, "action": {"add"}, "f.language": {"German"}}

		bad := url.Values{}
		for k, v := range form {
			bad[k] = v
		}

		bad.Set("csrf", "wrong")

		if rec := env.post(path, bad, withCookies(env.session)); rec.Code != http.StatusForbidden {
			t.Errorf("%s with a wrong token = %d, want 403", path, rec.Code)
		}

		bad.Del("csrf")

		if rec := env.post(path, bad, withCookies(env.session)); rec.Code != http.StatusForbidden {
			t.Errorf("%s without a token = %d, want 403", path, rec.Code)
		}

		form.Set("csrf", env.csrf)

		if rec := env.post(path, form, withCookies(env.session), withHeader("Origin", "https://evil.example")); rec.Code != http.StatusForbidden {
			t.Errorf("%s from a foreign origin = %d, want 403", path, rec.Code)
		}
	}

	if env.groupChat().Language != "French" {
		t.Errorf("a refused request changed the chat")
	}

	if policy, _ := env.service.AccessPolicy(context.Background()); policy != adminconfig.AccessPolicyAllowlist {
		t.Errorf("a refused request changed the policy to %q", policy)
	}

	if listed, _ := env.store.IsChatWhitelisted(context.Background(), privateChatID); listed {
		t.Errorf("a refused request changed the allowlist")
	}
}
