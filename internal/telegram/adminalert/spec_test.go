package adminalert

import (
	"strings"
	"testing"
	"time"
)

func TestSpecValidate(t *testing.T) {
	t.Parallel()

	valid := func(mut func(*Spec)) Spec {
		s := Spec{Key: "k", Kind: KindIncident, Title: "Title"}
		mut(&s)

		return s
	}

	tests := []struct {
		name    string
		spec    Spec
		wantErr string
	}{
		{"valid incident", Spec{Key: "k", Kind: KindIncident, Title: "T", Hint: "h", Grace: time.Minute, ResolveHold: DefaultResolveHold, UpdateLossWarning: true}, ""},
		{"valid event", Spec{Key: "k", Kind: KindEvent, Title: "T", Cooldown: time.Hour, Grace: time.Second}, ""},
		{"valid zero durations", valid(func(*Spec) {}), ""},
		{"empty key", valid(func(s *Spec) { s.Key = "" }), "empty key"},
		{"empty title", valid(func(s *Spec) { s.Title = "" }), "empty title"},
		{"unknown kind zero", valid(func(s *Spec) { s.Kind = 0 }), "unknown kind"},
		{"unknown kind high", valid(func(s *Spec) { s.Kind = 99 }), "unknown kind"},
		{"negative grace", valid(func(s *Spec) { s.Grace = -time.Second }), "negative grace"},
		{"negative hold", valid(func(s *Spec) { s.ResolveHold = -time.Second }), "negative resolve hold"},
		{"negative cooldown", Spec{Key: "k", Kind: KindEvent, Title: "T", Cooldown: -time.Second}, "negative cooldown"},
		{"newline in title", valid(func(s *Spec) { s.Title = "a\nb" }), "newline in title"},
		{"carriage return in title", valid(func(s *Spec) { s.Title = "a\rb" }), "newline in title"},
		{"hold on event", Spec{Key: "k", Kind: KindEvent, Title: "T", ResolveHold: time.Minute}, "resolve hold on an event"},
		{"loss warning on event", Spec{Key: "k", Kind: KindEvent, Title: "T", UpdateLossWarning: true}, "update loss warning on an event"},
		{"cooldown on incident", valid(func(s *Spec) { s.Cooldown = time.Minute }), "cooldown on an incident"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.spec.validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validate() = %v, want nil", err)
				}

				return
			}
			if err == nil {
				t.Fatalf("validate() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(strings.ToLower(err.Error()), tt.wantErr) {
				t.Fatalf("validate() = %q, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

func TestDefaultResolveHold(t *testing.T) {
	t.Parallel()
	if DefaultResolveHold != 2*time.Minute {
		t.Fatalf("DefaultResolveHold = %v, want 2m", DefaultResolveHold)
	}
}
