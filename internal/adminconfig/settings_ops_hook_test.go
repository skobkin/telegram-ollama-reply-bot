package adminconfig

import (
	"context"
	"testing"
)

// A stored global change notifies the hook with the stored value and the
// admin; a refused value notifies nothing.
func TestGlobalSettingChangesNotifyTheHook(t *testing.T) {
	t.Parallel()

	svc := NewService(&stubStore{global: GlobalSettings{ChatModel: "model-a"}}, nil, nil)
	type change struct {
		field, value string
		actor        int64
	}
	var got []change
	svc.OnGlobalSettingChanged(func(_ context.Context, field, value string, actorID int64) {
		got = append(got, change{field, value, actorID})
	})

	if err := svc.SetGlobalSetting(context.Background(), "log_level", "debug", 7); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := svc.SetGlobalSetting(context.Background(), "log_level", "verbose", 7); err == nil {
		t.Fatal("an unknown level must be refused")
	}
	if err := svc.ClearGlobalSetting(context.Background(), "chat_model", 8); err != nil {
		t.Fatalf("clear: %v", err)
	}

	want := []change{{"log_level", "debug", 7}, {"chat_model", "", 8}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("changes = %+v, want %+v", got, want)
	}
}
