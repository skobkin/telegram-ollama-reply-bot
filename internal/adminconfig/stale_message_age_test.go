package adminconfig

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStaleMessageAgeDuration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		age     StaleMessageAge
		want    time.Duration
		enabled bool
	}{
		{"2m", 2 * time.Minute, true},
		{"5m", 5 * time.Minute, true},
		{"10m", 10 * time.Minute, true},
		{"30m", 30 * time.Minute, true},
		{"1h", time.Hour, true},
		{"3h", 3 * time.Hour, true},
		{"off", 0, false},
		{"", 10 * time.Minute, true},
		{"unknown", 10 * time.Minute, true},
	}

	for _, tt := range tests {
		got, enabled := tt.age.Duration()
		if got != tt.want || enabled != tt.enabled {
			t.Errorf("%q.Duration() = %v, %v; want %v, %v", tt.age, got, enabled, tt.want, tt.enabled)
		}
	}

	if DefaultStaleMessageAge != "10m" {
		t.Fatalf("default = %q, want 10m", DefaultStaleMessageAge)
	}
	if d, ok := DefaultStaleMessageAge.Duration(); d != 10*time.Minute || !ok {
		t.Fatalf("default duration = %v, %v", d, ok)
	}
}

func TestStaleMessageAgeValues(t *testing.T) {
	t.Parallel()

	wantLabels := map[StaleMessageAge]string{
		"2m": "2 minutes", "5m": "5 minutes", "10m": "10 minutes", "30m": "30 minutes",
		"1h": "1 hour", "3h": "3 hours", "off": "Off (always reply)",
	}
	ages := StaleMessageAges()
	if len(ages) != len(wantLabels) {
		t.Fatalf("StaleMessageAges() = %v", ages)
	}
	for _, age := range ages {
		if !IsValidStaleMessageAge(string(age)) {
			t.Errorf("%q must be valid", age)
		}
		if got := StaleMessageAgeLabel(age); got != wantLabels[age] {
			t.Errorf("label(%q) = %q, want %q", age, got, wantLabels[age])
		}
	}
	for _, invalid := range []string{"", "1m", "10M", "on", "inherit", "24h"} {
		if IsValidStaleMessageAge(invalid) {
			t.Errorf("%q must be invalid", invalid)
		}
	}
	if options := StaleMessageAgeEnumOptions(); len(options) != len(ages) || options[0].Value != "2m" {
		t.Fatalf("enum options = %+v", options)
	}
}

func TestStaleMessageAgeFieldSpec(t *testing.T) {
	t.Parallel()

	var spec FieldSpec
	for _, candidate := range GlobalFieldSpecs() {
		if candidate.Name == "stale_message_age" {
			spec = candidate
		}
	}
	if spec.Kind != KindEnum || spec.Label != "Skip replies to messages older than" {
		t.Fatalf("global stale_message_age spec = %+v", spec)
	}
	for _, value := range []string{"2m", "5m", "10m", "30m", "1h", "3h", "off"} {
		if got, err := spec.ParseAndValidate(value); err != nil || got != value {
			t.Fatalf("parse %q = %q, %v", value, got, err)
		}
	}
	for _, value := range []string{"", "inherit", "10M", "on"} {
		if _, err := spec.ParseAndValidate(value); err == nil {
			t.Fatalf("stale_message_age accepted %q", value)
		}
	}

	for _, candidate := range ChatFieldSpecs() {
		if candidate.Name == "stale_message_age" {
			t.Fatal("stale_message_age is global only")
		}
	}

	svc := NewService(&stubStore{}, nil, nil)
	if !containsString(svc.GlobalFields(), "stale_message_age") || containsString(svc.ChatFields(), "stale_message_age") {
		t.Fatal("only the global field list must include stale_message_age")
	}
}

type failingGlobalStore struct {
	stubStore
	err error
}

func (s *failingGlobalStore) GetGlobalSettings(context.Context) (GlobalSettings, error) {
	return GlobalSettings{}, s.err
}

func TestServiceStaleMessageAge(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		global  StaleMessageAge
		want    time.Duration
		enabled bool
	}{
		{"unset resolves to the default", "", 10 * time.Minute, true},
		{"default", DefaultStaleMessageAge, 10 * time.Minute, true},
		{"short", "2m", 2 * time.Minute, true},
		{"long", "3h", 3 * time.Hour, true},
		{"off disables the rule", "off", 0, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			svc := NewService(&stubStore{global: GlobalSettings{StaleMessageAge: tt.global}}, nil, nil)
			got, enabled, err := svc.StaleMessageAge(context.Background())
			if err != nil || got != tt.want || enabled != tt.enabled {
				t.Fatalf("StaleMessageAge() = %v, %v, %v; want %v, %v", got, enabled, err, tt.want, tt.enabled)
			}
		})
	}

	boom := errors.New("boom")
	svc := NewService(&failingGlobalStore{err: boom}, nil, nil)
	if _, _, err := svc.StaleMessageAge(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("store error = %v, want it returned unchanged", err)
	}
}
