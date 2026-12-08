package adminconfig

import (
	"context"
	"testing"
)

func TestAnyGroupConfig(t *testing.T) {
	interactive := func(resolved ResolvedChatConfig) bool {
		return resolved.InteractionProfile == ProfileTalkLow
	}
	override := ChatSettings{InteractionProfile: ProfileTalkLow}

	tests := []struct {
		name   string
		global InteractionProfile
		chatID int64
		want   bool
	}{
		{name: "global defaults match", global: ProfileTalkLow, want: true},
		{name: "group override matches", chatID: -100, want: true},
		{name: "private chats are not groups", chatID: 100},
		{name: "nothing matches"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &perChatStore{stubStore: stubStore{global: GlobalSettings{DefaultInteractionProfile: tc.global}}}
			if tc.chatID != 0 {
				store.chats = []ChatCatalogEntry{{ChatID: tc.chatID}}
				store.settings = map[int64]ChatSettings{tc.chatID: override}
				store.found = map[int64]bool{tc.chatID: true}
			}

			got, err := NewService(store, nil, nil).AnyGroupConfig(context.Background(), interactive)
			if err != nil {
				t.Fatalf("AnyGroupConfig() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("AnyGroupConfig() = %v, want %v", got, tc.want)
			}
		})
	}
}
