package adminconfig

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func validCustomProfile() CustomProfile {
	return CustomProfile{
		ID:                     "custom:0000000a",
		Name:                   "Lively",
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

func TestIsCustomProfileID(t *testing.T) {
	for id, want := range map[InteractionProfile]bool{
		"custom:0123abcd":  true,
		"custom:ffffffff":  true,
		"custom:0123ABCD":  false,
		"custom:0123abc":   false,
		"custom:0123abcde": false,
		"custom:0123abcg":  false,
		"custom:":          false,
		"Custom:0123abcd":  false,
		"talk_low":         false,
		"":                 false,
	} {
		if got := IsCustomProfileID(id); got != want {
			t.Errorf("IsCustomProfileID(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestNewCustomProfileIDHasTheCustomShapeAndVaries(t *testing.T) {
	seen := map[InteractionProfile]bool{}
	for range 50 {
		id, err := NewCustomProfileID()
		if err != nil {
			t.Fatal(err)
		}
		if !IsCustomProfileID(id) {
			t.Fatalf("generated ID %q is not a custom profile ID", id)
		}
		seen[id] = true
	}
	if len(seen) < 45 {
		t.Fatalf("50 generated IDs gave only %d distinct values", len(seen))
	}
}

func TestValidateProfileName(t *testing.T) {
	for _, tc := range []struct {
		name    string
		input   string
		wantErr error
	}{
		{"plain", "Lively", nil},
		{"unicode", "Живой чат", nil},
		{"exactly 40 characters", strings.Repeat("a", 40), nil},
		{"one character", "x", nil},
		{"empty", "", ErrInvalidProfile},
		{"41 characters", strings.Repeat("a", 41), ErrInvalidProfile},
		{"41 multi-byte characters", strings.Repeat("я", 41), ErrInvalidProfile},
		{"leading space", " Lively", ErrInvalidProfile},
		{"trailing space", "Lively ", ErrInvalidProfile},
		{"only whitespace", "   ", ErrInvalidProfile},
		{"newline inside", "Live\nly", ErrInvalidProfile},
		{"tab inside", "Live\tly", ErrInvalidProfile},
		{"NUL", "Live\x00ly", ErrInvalidProfile},
		{"invalid UTF-8", "Live\xffly", ErrInvalidProfile},
		{"built-in display name", "Talk (high)", ErrProfileNameTaken},
		{"built-in display name, other case", "tALK (HIGH)", ErrProfileNameTaken},
		{"built-in ID", "talk_low", ErrProfileNameTaken},
		{"built-in ID, other case", "NON_INTERACTIVE", ErrProfileNameTaken},
		{"built-in label with extras", "Talk (high) 2", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateProfileName(tc.input)
			if tc.wantErr == nil && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestCustomProfileValidate(t *testing.T) {
	mutate := func(change func(*CustomProfile)) CustomProfile {
		p := validCustomProfile()
		change(&p)

		return p
	}

	for _, tc := range []struct {
		name    string
		profile CustomProfile
		valid   bool
	}{
		{"valid", validCustomProfile(), true},
		{"thresholds on the bounds", mutate(func(p *CustomProfile) { p.ReactionThreshold, p.ReplyThreshold = 0, 1 }), true},
		{"equal thresholds", mutate(func(p *CustomProfile) { p.ReactionThreshold, p.ReplyThreshold = 0.4, 0.4 }), true},
		{"both actions off", mutate(func(p *CustomProfile) { p.AllowReact, p.AllowReply = false, false }), true},
		{"both actions off ignores threshold order", mutate(func(p *CustomProfile) {
			p.AllowReact, p.AllowReply = false, false
			p.ReactionThreshold, p.ReplyThreshold = 0.9, 0.1
		}), true},
		{"reply only ignores threshold order", mutate(func(p *CustomProfile) {
			p.AllowReact = false
			p.ReactionThreshold, p.ReplyThreshold = 0.9, 0.1
		}), true},
		{"reaction threshold above reply", mutate(func(p *CustomProfile) { p.ReactionThreshold, p.ReplyThreshold = 0.6, 0.5 }), false},
		{"react only, reaction above reply", mutate(func(p *CustomProfile) {
			p.AllowReply = false
			p.ReactionThreshold, p.ReplyThreshold = 0.6, 0.5
		}), false},
		{"threshold below 0", mutate(func(p *CustomProfile) { p.ReactionThreshold = -0.01 }), false},
		{"threshold above 1", mutate(func(p *CustomProfile) { p.ReplyThreshold = 1.01 }), false},
		{"NaN penalty", mutate(func(p *CustomProfile) { p.IntrusionPenalty = math.NaN() }), false},
		{"infinite max intrusion", mutate(func(p *CustomProfile) { p.MaxIntrusion = math.Inf(1) }), false},
		{"suitability above 1", mutate(func(p *CustomProfile) { p.ReplySuitabilityMin = 2 }), false},
		{"weights sum below 1", mutate(func(p *CustomProfile) { p.RelevanceWeight, p.ContributionWeight = 0.4, 0.5 }), false},
		{"weights sum above 1", mutate(func(p *CustomProfile) { p.RelevanceWeight, p.ContributionWeight = 0.6, 0.6 }), false},
		{"weights sum within tolerance", mutate(func(p *CustomProfile) { p.RelevanceWeight, p.ContributionWeight = 0.1, 0.9 }), true},
		{"bad name", mutate(func(p *CustomProfile) { p.Name = "" }), false},
		{"built-in name", mutate(func(p *CustomProfile) { p.Name = "Talk (low)" }), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.profile.Validate()
			if tc.valid && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.valid && err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func TestAuditSummary(t *testing.T) {
	p := validCustomProfile()
	if got, want := p.AuditSummary(), "Lively; react on, reply on; thresholds 0.3/0.5"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}

	p.AllowReply, p.ReplyThreshold = false, 1
	if got, want := p.AuditSummary(), "Lively; react on, reply off; thresholds 0.3/1"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestProfileReferencedErrorMessageHasNoChatIDs(t *testing.T) {
	err := error(ErrProfileReferenced{Global: true, ChatIDs: []int64{-1001, -1002}})
	var referenced ErrProfileReferenced
	if !errors.As(err, &referenced) || !referenced.Global || len(referenced.ChatIDs) != 2 {
		t.Fatalf("errors.As lost the references: %+v", referenced)
	}
	if strings.Contains(err.Error(), "1001") {
		t.Fatalf("the message names a chat ID: %q", err.Error())
	}
}
