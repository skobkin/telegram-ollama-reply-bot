package adminconfig

import (
	"context"
	"testing"
	"time"
)

func TestShouldAllowChatDeniesOrdinaryChatsUnderDefaultPolicy(t *testing.T) {
	// Fresh install: allowlist policy with an empty allowlist denies
	// everything except admin DMs. The old implicit "empty = allow everyone"
	// behavior is gone.
	svc := NewService(&stubStore{}, nil, nil)

	allowed, err := svc.ShouldAllowChat(context.Background(), 100500, false)
	if err != nil {
		t.Fatalf("should allow chat: %v", err)
	}
	if allowed {
		t.Fatalf("empty allowlist must deny ordinary chats")
	}
}

func TestShouldAllowChatAlwaysAllowsAdminDM(t *testing.T) {
	svc := NewService(&stubStore{}, nil, nil)

	allowed, err := svc.ShouldAllowChat(context.Background(), 7, true)
	if err != nil {
		t.Fatalf("should allow chat: %v", err)
	}
	if !allowed {
		t.Fatalf("admin DM must always be allowed")
	}
}

func TestShouldAllowChatAllowlistMembership(t *testing.T) {
	svc := NewService(&stubStore{policy: AccessPolicyAllowlist, whitelistHit: true}, nil, nil)

	allowed, err := svc.ShouldAllowChat(context.Background(), 42, false)
	if err != nil {
		t.Fatalf("should allow chat: %v", err)
	}
	if !allowed {
		t.Fatalf("whitelisted chat must be allowed")
	}
}

func TestShouldAllowChatAllowAllPermitsEverything(t *testing.T) {
	svc := NewService(&stubStore{policy: AccessPolicyAllowAll, whitelistHit: false}, nil, nil)

	allowed, err := svc.ShouldAllowChat(context.Background(), -100999, false)
	if err != nil {
		t.Fatalf("should allow chat: %v", err)
	}
	if !allowed {
		t.Fatalf("allow_all must permit ordinary chats regardless of membership")
	}
}

func TestAccessPolicyNormalizesUnknownStoredValue(t *testing.T) {
	// A manually corrupted value must fail closed (allowlist), not open.
	svc := NewService(&stubStore{policy: AccessPolicy("bogus")}, nil, nil)

	policy, err := svc.AccessPolicy(context.Background())
	if err != nil {
		t.Fatalf("access policy: %v", err)
	}
	if policy != AccessPolicyAllowlist {
		t.Fatalf("unknown policy must normalize to allowlist, got %q", policy)
	}
}

func TestSetAccessPolicyValidatesBeforeStore(t *testing.T) {
	store := &stubStore{policy: AccessPolicyAllowlist}
	svc := NewService(store, nil, nil)

	if err := svc.SetAccessPolicy(context.Background(), AccessPolicy("bogus"), 1); err == nil {
		t.Fatalf("expected invalid policy to be rejected")
	}
	if store.policy != AccessPolicyAllowlist {
		t.Fatalf("rejected write must not change stored policy")
	}

	if err := svc.SetAccessPolicy(context.Background(), AccessPolicyAllowAll, 1); err != nil {
		t.Fatalf("set allow_all: %v", err)
	}
	if store.policy != AccessPolicyAllowAll {
		t.Fatalf("expected stored policy allow_all, got %q", store.policy)
	}
}

func TestSetAllowlistAddAndRemove(t *testing.T) {
	store := &stubStore{whitelist: []int64{5}}
	svc := NewService(store, nil, nil)

	if err := svc.SetAllowlist(context.Background(), 7, true, 1); err != nil {
		t.Fatalf("add allowlist chat: %v", err)
	}
	if got := store.whitelist; len(got) != 2 {
		t.Fatalf("expected two whitelist chats, got %v", got)
	}

	if err := svc.SetAllowlist(context.Background(), 7, false, 1); err != nil {
		t.Fatalf("remove allowlist chat: %v", err)
	}
	if got := store.whitelist; len(got) != 1 || got[0] != 5 {
		t.Fatalf("expected only chat 5 left, got %v", got)
	}
}

func TestAccessSummaryCountsEntries(t *testing.T) {
	svc := NewService(&stubStore{policy: AccessPolicyAllowAll, whitelist: []int64{1, 2, 3}}, nil, nil)

	summary, err := svc.AccessSummary(context.Background())
	if err != nil {
		t.Fatalf("access summary: %v", err)
	}
	if summary.Policy != AccessPolicyAllowAll || summary.AllowlistCount != 3 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}

func TestAllowlistJoinsCatalogDisplayData(t *testing.T) {
	svc := NewService(&stubStore{
		whitelist: []int64{-100123},
		chats: []ChatCatalogEntry{
			{ChatID: -100123, ChatType: "supergroup", Title: "Group Foo", Username: "groupfoo", DisplayName: "Group Foo"},
			{ChatID: 999, ChatType: "private", DisplayName: "Unrelated"},
		},
	}, nil, nil)

	entries, err := svc.Allowlist(context.Background())
	if err != nil {
		t.Fatalf("allowlist: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected one allowlist entry, got %d", len(entries))
	}
	entry := entries[0]
	if entry.ChatID != -100123 || entry.Title != "Group Foo" || entry.Username != "groupfoo" || entry.ChatType != "supergroup" {
		t.Fatalf("unexpected joined entry: %+v", entry)
	}
}

// Access writes take the service write lock like every other configuration
// write, so a snapshot fingerprint check cannot miss them.
func TestAccessWritesSerializeOnTheServiceWriteLock(t *testing.T) {
	ctx := context.Background()
	writes := map[string]func(*Service) error{
		"SetAccessPolicy":      func(s *Service) error { return s.SetAccessPolicy(ctx, AccessPolicyAllowAll, 7) },
		"SetAllowlist add":     func(s *Service) error { return s.SetAllowlist(ctx, -100, true, 7) },
		"SetAllowlist removal": func(s *Service) error { return s.SetAllowlist(ctx, -100, false, 7) },
	}

	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			svc := NewService(&stubStore{}, nil, nil)

			svc.writeMu.Lock()

			done := make(chan error, 1)
			go func() { done <- write(svc) }()

			select {
			case err := <-done:
				svc.writeMu.Unlock()
				t.Fatalf("%s finished while the write lock was held (err %v)", name, err)
			case <-time.After(50 * time.Millisecond):
			}

			svc.writeMu.Unlock()

			if err := <-done; err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
}
