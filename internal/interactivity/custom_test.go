package interactivity

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

type fakeProfileSource struct {
	mu       sync.Mutex
	profiles []adminconfig.CustomProfile
	err      error
	calls    int
}

func (f *fakeProfileSource) ListCustomProfiles(context.Context) ([]adminconfig.CustomProfile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	if f.err != nil {
		return nil, f.err
	}

	return append([]adminconfig.CustomProfile(nil), f.profiles...), nil
}

func (f *fakeProfileSource) set(profiles ...adminconfig.CustomProfile) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.profiles = profiles
}

func customFixture(id, name string) adminconfig.CustomProfile {
	return adminconfig.CustomProfile{
		ID:                     adminconfig.InteractionProfile(id),
		Name:                   name,
		AllowReact:             true,
		AllowReply:             true,
		ReactionThreshold:      0.3,
		ReplyThreshold:         0.5,
		RelevanceWeight:        0.4,
		ContributionWeight:     0.6,
		IntrusionPenalty:       0.4,
		ReactionSuitabilityMin: 0.5,
		ReplySuitabilityMin:    0.5,
		MaxIntrusion:           0.8,
		Revision:               1,
	}
}

func TestCatalogServesBuiltinsBeforeAndWithoutReload(t *testing.T) {
	catalog := NewCatalog(&fakeProfileSource{}, discardLogger())

	for _, id := range adminconfig.InteractionProfiles() {
		if _, ok := catalog.Lookup(id); !ok {
			t.Errorf("built-in %q does not resolve", id)
		}
	}
	if _, ok := catalog.Lookup("custom:0000000a"); ok {
		t.Error("an unknown custom ID resolved")
	}
	if got := len(catalog.List()); got != len(Profiles()) {
		t.Errorf("List has %d profiles before any reload, want %d", got, len(Profiles()))
	}

	var nilCatalog *Catalog
	if _, ok := nilCatalog.Lookup(adminconfig.ProfileTalkHigh); !ok {
		t.Error("a nil catalog must still resolve built-ins")
	}
	if len(nilCatalog.List()) != len(Profiles()) {
		t.Error("a nil catalog must list the built-ins")
	}
}

func TestCatalogReloadLookupAndOrder(t *testing.T) {
	ctx := context.Background()
	source := &fakeProfileSource{}
	source.set(customFixture("custom:0000000b", "zebra"), customFixture("custom:0000000a", "Alpha"))
	catalog := NewCatalog(source, discardLogger())

	if err := catalog.Reload(ctx); err != nil {
		t.Fatal(err)
	}

	profile, ok := catalog.Lookup("custom:0000000a")
	if !ok || profile.DisplayName != "Alpha" || !profile.Enabled || !profile.AllowReact || !profile.AllowReply {
		t.Fatalf("custom lookup = %+v, %v", profile, ok)
	}
	if profile.ReplyThreshold != 0.5 || profile.IntrusionPenalty != 0.4 {
		t.Fatalf("coefficients were not carried over: %+v", profile)
	}

	// Built-ins first in enum order, then the custom profiles in the order the
	// source lists them (by name).
	list := catalog.List()
	if len(list) != len(Profiles())+2 {
		t.Fatalf("List has %d profiles, want %d", len(list), len(Profiles())+2)
	}
	for i, builtin := range Profiles() {
		if list[i].ID != builtin.ID {
			t.Fatalf("List[%d] = %q, want built-in %q", i, list[i].ID, builtin.ID)
		}
	}
	if list[len(list)-2].DisplayName != "zebra" || list[len(list)-1].DisplayName != "Alpha" {
		t.Fatalf("custom profiles are not in source order: %q, %q", list[len(list)-2].DisplayName, list[len(list)-1].DisplayName)
	}

	// The returned list is a copy.
	list[0].DisplayName = "tampered"
	if catalog.List()[0].DisplayName == "tampered" {
		t.Fatal("List exposes the catalog's own slice")
	}
}

func TestCatalogReloadFollowsTheStore(t *testing.T) {
	ctx := context.Background()
	source := &fakeProfileSource{}
	source.set(customFixture("custom:0000000a", "Alpha"))
	catalog := NewCatalog(source, discardLogger())
	if err := catalog.Reload(ctx); err != nil {
		t.Fatal(err)
	}

	source.set()
	if _, ok := catalog.Lookup("custom:0000000a"); !ok {
		t.Fatal("the catalog must keep serving the loaded snapshot until Reload")
	}
	if err := catalog.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := catalog.Lookup("custom:0000000a"); ok {
		t.Fatal("a deleted profile still resolves after Reload")
	}
}

func TestCatalogReloadFailureKeepsTheCache(t *testing.T) {
	ctx := context.Background()
	source := &fakeProfileSource{}
	source.set(customFixture("custom:0000000a", "Alpha"))
	catalog := NewCatalog(source, discardLogger())
	if err := catalog.Reload(ctx); err != nil {
		t.Fatal(err)
	}

	source.err = errors.New("store down")
	if err := catalog.Reload(ctx); err == nil {
		t.Fatal("expected the read failure")
	}
	if _, ok := catalog.Lookup("custom:0000000a"); !ok {
		t.Fatal("a failed reload dropped the cached profiles")
	}
}

func TestCatalogLeavesOutInvalidStoredProfiles(t *testing.T) {
	broken := customFixture("custom:0000000b", "Broken")
	broken.ReactionThreshold = 2
	source := &fakeProfileSource{}
	source.set(customFixture("custom:0000000a", "Alpha"), broken)
	catalog := NewCatalog(source, discardLogger())

	if err := catalog.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := catalog.Lookup("custom:0000000b"); ok {
		t.Fatal("an invalid stored profile resolved")
	}
	if _, ok := catalog.Lookup("custom:0000000a"); !ok {
		t.Fatal("a valid profile was lost with the invalid one")
	}
}

func TestCatalogIsSafeForConcurrentUse(*testing.T) {
	ctx := context.Background()
	source := &fakeProfileSource{}
	catalog := NewCatalog(source, discardLogger())

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := range 50 {
				source.set(customFixture(fmt.Sprintf("custom:%08x", i), fmt.Sprintf("p%d-%d", i, j)))
				_ = catalog.Reload(ctx)
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				catalog.Lookup("custom:00000001")
				catalog.List()
			}
		}()
	}
	wg.Wait()
}

func TestCustomProfileWithBothActionsOffIsDisabled(t *testing.T) {
	custom := customFixture("custom:0000000a", "Quiet")
	custom.AllowReact, custom.AllowReply = false, false

	profile := ProfileFromCustom(custom)
	if profile.Enabled {
		t.Fatal("a custom profile with both actions off must be disabled")
	}
	if err := ValidateProfile(profile); err != nil {
		t.Fatalf("a disabled custom profile must validate: %v", err)
	}
}

func TestBuiltinProfileDefinitionCopiesEveryCoefficient(t *testing.T) {
	for _, builtin := range Profiles() {
		def, ok := BuiltinProfileDefinition(builtin.ID)
		if !ok {
			t.Fatalf("%q has no definition", builtin.ID)
		}
		if got := ProfileFromCustom(def); got.AllowReact != builtin.AllowReact || got.AllowReply != builtin.AllowReply ||
			got.ReactionThreshold != builtin.ReactionThreshold || got.ReplyThreshold != builtin.ReplyThreshold ||
			got.RelevanceWeight != builtin.RelevanceWeight || got.ContributionWeight != builtin.ContributionWeight ||
			got.IntrusionPenalty != builtin.IntrusionPenalty || got.ReactionSuitabilityMin != builtin.ReactionSuitabilityMin ||
			got.ReplySuitabilityMin != builtin.ReplySuitabilityMin || got.MaxIntrusion != builtin.MaxIntrusion {
			t.Errorf("%q: definition %+v does not match the built-in %+v", builtin.ID, got, builtin)
		}
	}
	if _, ok := BuiltinProfileDefinition("custom:0000000a"); ok {
		t.Fatal("a custom ID has a built-in definition")
	}
}

// The adminconfig validation of stored profiles and ValidateProfile of the
// engine are one rule set written twice (adminconfig cannot import this
// package): they must accept and reject the same inputs. The grid sets each
// coefficient to every boundary and non-finite value, under every action
// combination and threshold ordering, plus the weight-sum tolerance edge.
func TestCustomProfileValidationMatchesValidateProfile(t *testing.T) {
	base := customFixture("custom:0000000a", "Probe")

	const epsilon = 1e-9
	values := []float64{math.NaN(), math.Inf(1), math.Inf(-1), -epsilon, 0, 1, 1 + epsilon, 0.5}
	setters := map[string]func(*adminconfig.CustomProfile, float64){
		"reaction_threshold":       func(p *adminconfig.CustomProfile, v float64) { p.ReactionThreshold = v },
		"reply_threshold":          func(p *adminconfig.CustomProfile, v float64) { p.ReplyThreshold = v },
		"relevance_weight":         func(p *adminconfig.CustomProfile, v float64) { p.RelevanceWeight = v },
		"contribution_weight":      func(p *adminconfig.CustomProfile, v float64) { p.ContributionWeight = v },
		"intrusion_penalty":        func(p *adminconfig.CustomProfile, v float64) { p.IntrusionPenalty = v },
		"reaction_suitability_min": func(p *adminconfig.CustomProfile, v float64) { p.ReactionSuitabilityMin = v },
		"reply_suitability_min":    func(p *adminconfig.CustomProfile, v float64) { p.ReplySuitabilityMin = v },
		"max_intrusion":            func(p *adminconfig.CustomProfile, v float64) { p.MaxIntrusion = v },
	}
	orderings := map[string][2]float64{"ordered": {0.2, 0.6}, "equal": {0.4, 0.4}, "inverted": {0.9, 0.1}}

	check := func(t *testing.T, label string, p adminconfig.CustomProfile) {
		t.Helper()

		engineErr := ValidateProfile(ProfileFromCustom(p))
		storeErr := p.Validate()
		if (engineErr == nil) != (storeErr == nil) {
			t.Fatalf("%s: ValidateProfile = %v, CustomProfile.Validate = %v: the rules diverged (%+v)", label, engineErr, storeErr, p)
		}
	}

	for _, react := range []bool{false, true} {
		for _, reply := range []bool{false, true} {
			for orderName, thresholds := range orderings {
				for field, set := range setters {
					for _, value := range values {
						p := base
						p.AllowReact, p.AllowReply = react, reply
						p.ReactionThreshold, p.ReplyThreshold = thresholds[0], thresholds[1]
						set(&p, value)
						check(t, fmt.Sprintf("react=%v reply=%v %s %s=%v", react, reply, orderName, field, value), p)
					}
				}

				// The weight-sum tolerance edge, on both sides of 1.
				for _, delta := range []float64{0, epsilon / 2, epsilon, 2 * epsilon, -epsilon / 2, -epsilon, -2 * epsilon} {
					p := base
					p.AllowReact, p.AllowReply = react, reply
					p.ReactionThreshold, p.ReplyThreshold = thresholds[0], thresholds[1]
					p.RelevanceWeight, p.ContributionWeight = 0.4, 0.6+delta
					check(t, fmt.Sprintf("react=%v reply=%v %s weight delta %v", react, reply, orderName, delta), p)
				}
			}
		}
	}
}

// TestEngineDecidesWithACustomProfile pins the engine lookup: the same answers
// that make the built-in Talk (low) reply are ignored under a custom profile
// with stricter thresholds, replied to under a lenient one, and ignored when
// the custom ID is unknown or both its actions are off.
func TestEngineDecidesWithACustomProfile(t *testing.T) {
	ctx := context.Background()

	strict := customFixture("custom:0000000a", "Strict")
	strict.IntrusionPenalty = 1
	strict.ReactionThreshold, strict.ReplyThreshold = 0.95, 0.99
	lenient := customFixture("custom:0000000b", "Lenient")
	lenient.ReactionThreshold, lenient.ReplyThreshold = 0.1, 0.2
	quiet := customFixture("custom:0000000c", "Quiet")
	quiet.AllowReact, quiet.AllowReply = false, false

	source := &fakeProfileSource{}
	source.set(strict, lenient, quiet)
	catalog := NewCatalog(source, discardLogger())
	if err := catalog.Reload(ctx); err != nil {
		t.Fatal(err)
	}

	decide := func(t *testing.T, id adminconfig.InteractionProfile, lookup func(adminconfig.InteractionProfile) (Profile, bool)) (ActionDecision, int) {
		t.Helper()

		deps, client, _, _, _ := testEngineDeps(t)
		deps.Profiles = lookup
		engine, err := NewEngine(deps, discardLogger())
		if err != nil {
			t.Fatal(err)
		}
		input := testInput()
		input.Profile = id
		decision, err := engine.Decide(ctx, input)
		if err != nil {
			t.Fatalf("decide: %v", err)
		}

		return decision, client.calls
	}

	builtin, _ := decide(t, adminconfig.ProfileTalkLow, catalog.Lookup)
	if builtin.Action != ActionReply {
		t.Fatalf("built-in talk_low = %s/%s, want reply", builtin.Action, builtin.Reason)
	}

	if got, _ := decide(t, "custom:0000000a", catalog.Lookup); got.Action != ActionIgnore {
		t.Fatalf("strict custom = %s/%s, want ignore", got.Action, got.Reason)
	}
	if got, _ := decide(t, "custom:0000000b", catalog.Lookup); got.Action != ActionReply {
		t.Fatalf("lenient custom = %s/%s, want reply", got.Action, got.Reason)
	}

	got, calls := decide(t, "custom:0000000c", catalog.Lookup)
	if got.Action != ActionIgnore || got.Reason != ReasonProfileDisabled || calls != 0 {
		t.Fatalf("quiet custom = %s/%s with %d backend calls, want a disabled no-op", got.Action, got.Reason, calls)
	}

	got, calls = decide(t, "custom:0000000d", catalog.Lookup)
	if got.Action != ActionIgnore || got.Reason != ReasonProfileDisabled || calls != 0 {
		t.Fatalf("unknown custom = %s/%s with %d backend calls, want a disabled no-op", got.Action, got.Reason, calls)
	}

	// Without a lookup only the built-ins resolve.
	if got, _ := decide(t, "custom:0000000b", nil); got.Action != ActionIgnore {
		t.Fatalf("custom ID without a lookup = %s, want ignore", got.Action)
	}
	if got, _ := decide(t, adminconfig.ProfileTalkLow, nil); got.Action != ActionReply {
		t.Fatalf("built-in without a lookup = %s, want reply", got.Action)
	}
}

func TestCatalogCustomProfileOptionsListNamesByNameOnly(t *testing.T) {
	source := &fakeProfileSource{}
	source.set(customFixture("custom:0000000b", "zebra"), customFixture("custom:0000000a", "Alpha"))
	catalog := NewCatalog(source, discardLogger())

	if got := catalog.CustomProfileOptions(); len(got) != 0 {
		t.Fatalf("before a reload: %v", got)
	}
	if err := catalog.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}

	got := catalog.CustomProfileOptions()
	if len(got) != 2 || got[0].Value != "custom:0000000b" || got[0].Label != "zebra" || got[1].Value != "custom:0000000a" || got[1].Label != "Alpha" {
		t.Fatalf("options = %v, want the custom profiles in catalog order, no built-ins", got)
	}

	var none *Catalog
	if len(none.CustomProfileOptions()) != 0 {
		t.Fatal("a nil catalog has no custom profiles")
	}
}
