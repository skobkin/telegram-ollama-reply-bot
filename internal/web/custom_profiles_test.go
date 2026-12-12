package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/statistics"
)

// withProfiles wires the label catalog the way the application does and
// creates the named custom profiles from the talk_low built-in. The catalog is
// process-wide, so the tests using it are not parallel.
func withProfiles(t *testing.T, env *settingsEnv, names ...string) []adminconfig.CustomProfile {
	t.Helper()

	catalog := interactivity.NewCatalog(env.store, nil)
	env.service.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)
	adminconfig.RegisterProfileCatalog(catalog)
	env.service.OnProfilesChanged(catalog.Reload)
	env.srv.deps.Profiles = catalog
	t.Cleanup(func() { adminconfig.RegisterProfileCatalog(nil) })

	created := make([]adminconfig.CustomProfile, 0, len(names))
	for _, name := range names {
		profile, err := env.service.CreateProfile(context.Background(), adminconfig.ProfileTalkLow, name, testAdminID)
		if err != nil {
			t.Fatalf("create %q: %v", name, err)
		}

		created = append(created, profile)
	}

	return created
}

var optionPattern = regexp.MustCompile(`<option value="([^"]*)"[^>]*>([^<]*)</option>`)

// selectOptions returns the values and labels of the named select.
func selectOptions(t *testing.T, body, name string) (values, labels []string) {
	t.Helper()

	start := strings.Index(body, `name="`+name+`"`)
	if start < 0 {
		t.Fatalf("no control %s in the page", name)
	}

	rest := body[start:]
	end := strings.Index(rest, "</select>")
	if end < 0 {
		t.Fatalf("control %s is not a select", name)
	}

	for _, match := range optionPattern.FindAllStringSubmatch(rest[:end], -1) {
		values = append(values, match[1])
		labels = append(labels, strings.TrimSpace(match[2]))
	}

	return values, labels
}

func TestProfileSelectsListCustomProfilesAfterTheBuiltinsByName(t *testing.T) {
	env := newChatEnv(t)
	profiles := withProfiles(t, env, "Zebra", "alpha")

	for _, tc := range []struct{ page, control string }{
		{settingsPath, "f.default_interaction_profile"},
		{groupSettings, "f.interaction_profile"},
	} {
		values, labels := selectOptions(t, env.getPage(tc.page).Body.String(), tc.control)

		builtin := adminconfig.InteractionProfiles()
		if len(values) != len(builtin)+2 {
			t.Fatalf("%s: %d options %v, want %d", tc.control, len(values), values, len(builtin)+2)
		}
		for i, profile := range builtin {
			if values[i] != string(profile) {
				t.Errorf("%s: option %d = %q, want built-in %q", tc.control, i, values[i], profile)
			}
		}

		// Custom profiles by name, case-insensitively: alpha before Zebra.
		if values[len(builtin)] != string(profiles[1].ID) || labels[len(builtin)] != "alpha" ||
			values[len(builtin)+1] != string(profiles[0].ID) || labels[len(builtin)+1] != "Zebra" {
			t.Errorf("%s: custom options = %v / %v", tc.control, values[len(builtin):], labels[len(builtin):])
		}
	}
}

func TestAssigningACustomProfileThroughTheGlobalForm(t *testing.T) {
	env := newChatEnv(t)
	profile := withProfiles(t, env, "Lively")[0]

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.default_interaction_profile", string(profile.ID))

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d", review.Code)
	}

	body := review.Body.String()
	if !strings.Contains(body, "Lively becomes the global default interaction profile") {
		t.Errorf("the review note does not name the custom profile: %s", body)
	}
	if strings.Contains(body, string(profile.ID)+"<") {
		t.Errorf("the review shows the raw profile ID")
	}

	save := env.postForm("/global/settings/save", reviewForm(t, body))
	if save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", save.Code)
	}
	if got := env.global().DefaultInteractionProfile; got != profile.ID {
		t.Fatalf("stored profile = %q", got)
	}

	// The page shows the name, selected, and never the ID as text.
	page := env.settingsPage().Body.String()
	values, _ := selectOptions(t, page, "f.default_interaction_profile")
	if !strings.Contains(page, `value="`+string(profile.ID)+`" selected`) || len(values) == 0 {
		t.Errorf("the custom profile is not the selected option")
	}
}

func TestAssigningACustomProfileToAChat(t *testing.T) {
	env := newChatEnv(t)
	profile := withProfiles(t, env, "Lively")[0]

	review := reviewChat(t, env, func(f url.Values) {
		f.Set("f.interaction_profile", string(profile.ID))
	})
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d", review.Code)
	}
	if !strings.Contains(review.Body.String(), "Lively") {
		t.Errorf("the review does not show the profile name: %s", review.Body.String())
	}

	save := env.postForm(groupSettings+"/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", save.Code)
	}
	if got := env.groupChat().InteractionProfile; got != profile.ID {
		t.Fatalf("stored chat profile = %q", got)
	}
	if !strings.Contains(env.getPage(groupSettings).Body.String(), "Lively") {
		t.Errorf("the chat page does not show the profile name")
	}
}

func TestAnInertCustomProfileCarriesNoProactiveNote(t *testing.T) {
	env := newChatEnv(t)
	profile := withProfiles(t, env, "Quiet")[0]

	inert := profile
	inert.AllowReact, inert.AllowReply = false, false
	if _, err := env.service.UpdateProfile(context.Background(), inert, profile.Revision, testAdminID); err != nil {
		t.Fatalf("update: %v", err)
	}

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.default_interaction_profile", string(profile.ID))

	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d", review.Code)
	}
	if strings.Contains(review.Body.String(), "global default interaction profile") {
		t.Errorf("a profile with both actions off carries the proactive note")
	}
}

func TestAMissingCustomProfileIsRefusedByTheReview(t *testing.T) {
	env := newChatEnv(t)
	withProfiles(t, env)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.default_interaction_profile", "custom:deadbeef")

	review := env.postForm("/global/settings/review", form)
	body := review.Body.String()
	if review.Code == http.StatusSeeOther || !strings.Contains(body, "This profile no longer exists.") {
		t.Fatalf("the review of a missing profile was not refused (status %d)", review.Code)
	}
	if strings.Contains(body, "becomes the global default") {
		t.Errorf("the review describes a change to a profile that does not exist")
	}

	chat := reviewChat(t, env, func(f url.Values) {
		f.Set("f.interaction_profile", "custom:deadbeef")
	})
	if chat.Code == http.StatusSeeOther || !strings.Contains(chat.Body.String(), "This profile no longer exists.") {
		t.Fatalf("the chat review of a missing profile was not refused (status %d)", chat.Code)
	}
}

func TestAProfileDeletedAfterTheReviewIsRefusedByTheSave(t *testing.T) {
	env := newChatEnv(t)
	profile := withProfiles(t, env, "Lively")[0]

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.default_interaction_profile", string(profile.ID))
	review := env.postForm("/global/settings/review", form)
	if review.Code != http.StatusOK {
		t.Fatalf("review = %d", review.Code)
	}

	chatReview := reviewChat(t, env, func(f url.Values) {
		f.Set("f.interaction_profile", string(profile.ID))
	})
	if chatReview.Code != http.StatusOK {
		t.Fatalf("chat review = %d", chatReview.Code)
	}

	if err := env.service.DeleteProfile(context.Background(), profile.ID, testAdminID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code == http.StatusSeeOther || !strings.Contains(save.Body.String(), "custom profile not found") {
		t.Fatalf("a missing profile was saved or the refusal is not shown (status %d)", save.Code)
	}
	if got := env.global().DefaultInteractionProfile; strings.HasPrefix(string(got), "custom:") {
		t.Fatalf("a missing profile was stored: %q", got)
	}

	chatSave := env.postForm(groupSettings+"/save", reviewForm(t, chatReview.Body.String()))
	if chatSave.Code == http.StatusSeeOther || env.groupChat().InteractionProfile != "" {
		t.Fatalf("a missing profile was assigned to a chat (status %d, stored %q)", chatSave.Code, env.groupChat().InteractionProfile)
	}
}

// A custom profile's statistics page marks its own thresholds and reads its
// name; the page is reachable through the scope bar's profile filter.
func TestStatsScoresMarkACustomProfilesThresholds(t *testing.T) {
	const id = adminconfig.InteractionProfile("custom:aaaaaaaa")

	adminconfig.RegisterProfileCatalog(stubProfileLabels{{Value: string(id), Label: "Lively"}})
	t.Cleanup(func() { adminconfig.RegisterProfileCatalog(nil) })

	h, _ := newStatsHarness(t, nil, func(c *statistics.Collector) {
		scores := &statistics.ScoreSet{Base: 0.5, Relevance: 0.6, Contribution: 0.4, Intrusion: 0.1, ReactSuitability: 0.7, ReplySuitability: 0.3}
		keys := statistics.InteractionKeys{ChatID: -100, Profile: string(id), DecisionModel: "m-a"}
		epoch := c.BeginSubmission(-100)
		c.RecordDecision(statistics.DecisionObservation{Epoch: epoch, Keys: keys, Outcome: statistics.OutcomeSelectedReact, Scores: scores, DecisionLatency: time.Second})
	})
	h.srv.deps.Profiles = stubProfileCatalog(func(want adminconfig.InteractionProfile) (interactivity.Profile, bool) {
		if want == id {
			return interactivity.Profile{ID: id, Enabled: true, AllowReact: true, ReactionThreshold: 0.21, MaxIntrusion: 0.8}, true
		}

		return interactivity.ProfileByID(want)
	})
	session := h.signIn()

	body := h.get("/statistics/scores?profile="+string(id), withCookies(session)).Body.String()
	if !strings.Contains(body, "Base score: Lively") {
		t.Errorf("the page does not name the profile")
	}
	if !strings.Contains(figureHTML(t, body, "base"), `data-marker="0.21"`) {
		t.Errorf("the custom profile's threshold is not marked:\n%s", figureHTML(t, body, "base"))
	}
	if !strings.Contains(body, `<option value="`+string(id)+`" selected>`) && !strings.Contains(body, string(id)+`" selected`) {
		t.Errorf("the scope bar does not offer the custom profile as selected")
	}
}

// stubProfileCatalog is a ProfileCatalog over a lookup function; it lists the
// built-ins only.
type stubProfileCatalog func(adminconfig.InteractionProfile) (interactivity.Profile, bool)

func (f stubProfileCatalog) Lookup(id adminconfig.InteractionProfile) (interactivity.Profile, bool) {
	return f(id)
}

func (f stubProfileCatalog) List() []interactivity.Profile { return interactivity.Profiles() }

type stubProfileLabels []adminconfig.EnumOption

func (c stubProfileLabels) CustomProfileOptions() []adminconfig.EnumOption { return c }
