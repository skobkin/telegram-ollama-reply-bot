package adminconfig

import (
	"context"
	"testing"
)

// TestResolveChatConfigURLFetchPolicy covers inherit and override for chats
// with and without a settings row, the global-only (chatID 0) resolution, and
// the fallback of an unset global value to the restricted default.
func TestResolveChatConfigURLFetchPolicy(t *testing.T) {
	tests := []struct {
		name      string
		global    URLFetchPolicy
		chat      ChatSettings
		chatFound bool
		chatID    int64
		want      URLFetchPolicy
	}{
		{"unset global defaults to known only", "", ChatSettings{}, false, 1, URLFetchKnownOnly},
		{"global unrestricted, no chat row", URLFetchUnrestricted, ChatSettings{}, false, 1, URLFetchUnrestricted},
		{"global off, chat inherits", URLFetchOff, ChatSettings{}, true, 1, URLFetchOff},
		{"chat restricts", URLFetchUnrestricted, ChatSettings{URLFetchPolicy: URLFetchKnownOnly}, true, 1, URLFetchKnownOnly},
		{"chat opens up", URLFetchOff, ChatSettings{URLFetchPolicy: URLFetchUnrestricted}, true, 1, URLFetchUnrestricted},
		{"chat turns off", URLFetchKnownOnly, ChatSettings{URLFetchPolicy: URLFetchOff}, true, 1, URLFetchOff},
		{"global-only resolution ignores chat rows", URLFetchOff, ChatSettings{URLFetchPolicy: URLFetchUnrestricted}, true, 0, URLFetchOff},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			svc := NewService(&stubStore{
				global:    GlobalSettings{URLFetchPolicy: tt.global},
				chat:      tt.chat,
				chatFound: tt.chatFound,
			}, nil, nil)

			resolved, err := svc.ResolveChatConfig(context.Background(), tt.chatID)
			if err != nil {
				t.Fatalf("resolve chat config: %v", err)
			}
			if resolved.URLFetchPolicy != tt.want {
				t.Fatalf("url fetch policy = %q, want %q", resolved.URLFetchPolicy, tt.want)
			}
		})
	}
}

func TestURLFetchPolicyFieldSpecs(t *testing.T) {
	t.Parallel()

	for scope, specs := range map[string][]FieldSpec{"global": GlobalFieldSpecs(), "chat": ChatFieldSpecs()} {
		var spec FieldSpec
		for _, candidate := range specs {
			if candidate.Name == "url_fetch_policy" {
				spec = candidate
			}
		}
		if spec.Kind != KindEnum {
			t.Fatalf("%s url_fetch_policy spec = %+v, want an enum", scope, spec)
		}
		for _, value := range []string{"unrestricted", "known_only", "off"} {
			if got, err := spec.ParseAndValidate(value); err != nil || got != value {
				t.Fatalf("%s parse %q = %q, %v", scope, value, got, err)
			}
		}
		for _, value := range []string{"", "inherit", "KNOWN_ONLY", "on"} {
			if _, err := spec.ParseAndValidate(value); err == nil {
				t.Fatalf("%s url_fetch_policy accepted %q", scope, value)
			}
		}
	}

	svc := NewService(&stubStore{}, nil, nil)
	if !containsString(svc.GlobalFields(), "url_fetch_policy") || !containsString(svc.ChatFields(), "url_fetch_policy") {
		t.Fatal("service field lists must include url_fetch_policy")
	}
}

func TestEffectiveChatConfigURLFetchPolicySource(t *testing.T) {
	t.Parallel()

	find := func(store *stubStore) EffectiveField {
		cfg, err := NewService(store, nil, nil).EffectiveChatConfig(context.Background(), 1)
		if err != nil {
			t.Fatalf("effective chat config: %v", err)
		}
		for _, field := range cfg.Fields {
			if field.Spec.Name == "url_fetch_policy" {
				return field
			}
		}
		t.Fatal("url_fetch_policy missing from the effective chat config")

		return EffectiveField{}
	}

	unset := find(&stubStore{})
	if unset.Overridden || unset.Effective != "known_only" || unset.GlobalValue != "known_only" {
		t.Fatalf("unset field = %+v", unset)
	}

	overridden := find(&stubStore{
		global:    GlobalSettings{URLFetchPolicy: URLFetchUnrestricted},
		chat:      ChatSettings{URLFetchPolicy: URLFetchOff},
		chatFound: true,
	})
	if !overridden.Overridden || overridden.Source != SourceChatOverride ||
		overridden.Effective != "off" || overridden.GlobalValue != "unrestricted" {
		t.Fatalf("overridden field = %+v", overridden)
	}
}
