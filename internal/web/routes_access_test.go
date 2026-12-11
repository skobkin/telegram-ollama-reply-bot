package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func (e *settingsEnv) policy() adminconfig.AccessPolicy {
	e.t.Helper()

	policy, err := e.service.AccessPolicy(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}

	return policy
}

func (e *settingsEnv) listed(chatID int64) bool {
	e.t.Helper()

	listed, err := e.store.IsChatWhitelisted(context.Background(), chatID)
	if err != nil {
		e.t.Fatal(err)
	}

	return listed
}

func TestAccessShowsPolicyAndAllowlist(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	if err := env.service.SetAllowlist(context.Background(), groupChatID, true, testAdminID); err != nil {
		t.Fatal(err)
	}

	rec := env.getPage("/access")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{
		"allowlist", "Only allowlisted chats are served", "Gophers Club", "-1001000000001",
		`href="/access/remove/-1001000000001"`, `href="/access/policy/allow_all"`, `action="/access/allowlist"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("access page lacks %q", want)
		}
	}

	if strings.Contains(body, "Rustaceans") {
		t.Errorf("the allowlist shows a chat that is not on it")
	}

	// Admin identities are not printed.
	if strings.Contains(body, "added by") {
		t.Errorf("the page prints who added an entry")
	}
}

func TestAccessEmptyAllowlistWarns(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	if body := env.getPage("/access").Body.String(); !strings.Contains(body, "empty") {
		t.Errorf("an empty allowlist is not called out")
	}
}

func TestPolicyChangeNeedsTheConfirmationStep(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	// The GET is the confirmation and changes nothing.
	confirm := env.getPage("/access/policy/allow_all")
	if confirm.Code != http.StatusOK {
		t.Fatalf("confirmation status = %d", confirm.Code)
	}

	for _, want := range []string{"EVERY chat", `action="/access/policy"`, `name="confirm"`, `name="policy" value="allow_all"`} {
		if !strings.Contains(confirm.Body.String(), want) {
			t.Errorf("confirmation lacks %q", want)
		}
	}

	if env.policy() != adminconfig.AccessPolicyAllowlist {
		t.Fatalf("the confirmation page changed the policy")
	}

	// A POST that skipped it changes nothing and leads to it.
	rec := env.postForm("/access/policy", url.Values{"policy": {"allow_all"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/access/policy/allow_all" {
		t.Fatalf("unconfirmed POST = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	if env.policy() != adminconfig.AccessPolicyAllowlist {
		t.Fatalf("an unconfirmed POST changed the policy")
	}

	rec = env.postForm("/access/policy", url.Values{"policy": {"allow_all"}, "confirm": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/access" {
		t.Fatalf("confirmed POST = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	if env.policy() != adminconfig.AccessPolicyAllowAll {
		t.Errorf("policy = %q after the confirmed change", env.policy())
	}

	if !strings.Contains(env.getPage("/access").Body.String(), "Policy switched to allow_all") {
		t.Errorf("no confirmation flash")
	}
}

func TestPolicyConfirmationWarnsAboutAnEmptyAllowlist(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	if err := env.service.SetAccessPolicy(context.Background(), adminconfig.AccessPolicyAllowAll, testAdminID); err != nil {
		t.Fatal(err)
	}

	body := env.getPage("/access/policy/allowlist").Body.String()
	if !strings.Contains(body, "allowlist is EMPTY") {
		t.Errorf("no warning that all ordinary chats would be denied")
	}
}

func TestPolicyRefusesUnknownValuesAndNoOps(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	if rec := env.getPage("/access/policy/bogus"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown policy page = %d, want 404", rec.Code)
	}

	if rec := env.postForm("/access/policy", url.Values{"policy": {"bogus"}, "confirm": {"1"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown policy POST = %d, want 400", rec.Code)
	}

	// Switching to the active policy is a notice, not a confirmation.
	rec := env.getPage("/access/policy/allowlist")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/access" {
		t.Errorf("already-active policy = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestAllowlistAddsAKnownChat(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	rec := env.postForm("/access/allowlist", url.Values{"chat": {"-1001000000002"}, "action": {"add"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/access" {
		t.Fatalf("add = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	if !env.listed(superChatID) {
		t.Errorf("the chat was not added")
	}

	if !strings.Contains(env.getPage("/access").Body.String(), "Rustaceans") {
		t.Errorf("the added chat is not listed")
	}
}

func TestAllowlistAddFromTheChatHubReturnsThere(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	rec := env.postForm("/access/allowlist", url.Values{"chat": {"4242"}, "action": {"add"}, "return": {"chat"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/chats/4242" {
		t.Fatalf("add = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestAllowlistRefusesAChatTheBotHasNotSeen(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	for _, id := range []string{"-999", "abc", "0", ""} {
		rec := env.postForm("/access/allowlist", url.Values{"chat": {id}, "action": {"add"}})
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/access" {
			t.Errorf("add %q = %d to %q", id, rec.Code, rec.Header().Get("Location"))
		}
	}

	if env.listed(-999) {
		t.Errorf("an unseen chat was added")
	}

	// The flash shows the last refusal, an empty id.
	if !strings.Contains(env.getPage("/access").Body.String(), "not a chat id") {
		t.Errorf("no explanation for the refused add")
	}

	env.postForm("/access/allowlist", url.Values{"chat": {"-999"}, "action": {"add"}})

	if !strings.Contains(env.getPage("/access").Body.String(), "not known to the bot") {
		t.Errorf("no explanation for an unseen chat")
	}
}

func TestAllowlistRemovalNeedsTheConfirmationStep(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	if err := env.service.SetAllowlist(context.Background(), groupChatID, true, testAdminID); err != nil {
		t.Fatal(err)
	}

	confirm := env.getPage("/access/remove/-1001000000001")
	if confirm.Code != http.StatusOK {
		t.Fatalf("confirmation status = %d", confirm.Code)
	}

	for _, want := range []string{"Gophers Club", "stop being served", `action="/access/allowlist"`, `name="confirm"`} {
		if !strings.Contains(confirm.Body.String(), want) {
			t.Errorf("confirmation lacks %q", want)
		}
	}

	if !env.listed(groupChatID) {
		t.Fatalf("the confirmation page removed the chat")
	}

	rec := env.postForm("/access/allowlist", url.Values{"chat": {"-1001000000001"}, "action": {"remove"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/access/remove/-1001000000001" || !env.listed(groupChatID) {
		t.Fatalf("unconfirmed removal = %d to %q, listed %v", rec.Code, rec.Header().Get("Location"), env.listed(groupChatID))
	}

	rec = env.postForm("/access/allowlist", url.Values{"chat": {"-1001000000001"}, "action": {"remove"}, "confirm": {"1"}})
	if rec.Code != http.StatusSeeOther || env.listed(groupChatID) {
		t.Errorf("confirmed removal = %d, still listed %v", rec.Code, env.listed(groupChatID))
	}
}

func TestAllowlistRemovalOfAChatNotListedGoesBack(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	rec := env.getPage("/access/remove/4242")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/access" {
		t.Errorf("removal page of an unlisted chat = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	if rec := env.getPage("/access/remove/abc"); rec.Code != http.StatusNotFound {
		t.Errorf("bad id = %d, want 404", rec.Code)
	}
}

func TestAllowlistRejectsUnknownActions(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	if rec := env.postForm("/access/allowlist", url.Values{"chat": {"4242"}, "action": {"bogus"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown action = %d, want 400", rec.Code)
	}
}

func TestConfirmedPolicyAlreadyActiveIsANoOp(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	const earlier = int64(77)

	if err := env.service.SetAccessPolicy(context.Background(), adminconfig.AccessPolicyAllowlist, earlier); err != nil {
		t.Fatal(err)
	}

	before, err := env.store.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	rec := env.postForm("/access/policy", url.Values{"policy": {"allowlist"}, "confirm": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/access" {
		t.Fatalf("confirmed POST of the active policy = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	after, err := env.store.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if after.UpdatedBy != earlier || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("audit fields rewritten: by %d at %v, was by %d at %v", after.UpdatedBy, after.UpdatedAt, earlier, before.UpdatedAt)
	}

	body := env.getPage("/access").Body.String()
	if !strings.Contains(body, "already active") || strings.Contains(body, "switched") {
		t.Errorf("flash must say the policy is already active, not that it was switched")
	}
}

func TestConfirmedRemovalOfAChatNotOnTheAllowlistSaysSo(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	rec := env.postForm("/access/allowlist", url.Values{"chat": {"-1001000000001"}, "action": {"remove"}, "confirm": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/access" {
		t.Fatalf("removal = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	body := env.getPage("/access").Body.String()
	if !strings.Contains(body, "not on the allowlist") || strings.Contains(body, "Removed from the allowlist") {
		t.Errorf("removing a chat that is not listed must not report success")
	}
}
