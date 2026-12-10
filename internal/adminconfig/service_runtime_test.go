package adminconfig

import (
	"context"
	"testing"
	"time"
)

func TestResolveChatConfigCarriesRuntimeSettings(t *testing.T) {
	ctx := context.Background()
	runtime := DefaultRuntimeSettings()
	runtime.StickerProactiveCooldown = 0
	runtime.ProcessingTimeout = 2 * time.Minute
	store := &stubStore{global: GlobalSettings{Runtime: &runtime, ImageRecognitionEnabled: true}}
	svc := NewService(store, nil, nil)

	resolved, err := svc.ResolveChatConfig(ctx, 0)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !resolved.Runtime.Equal(runtime) {
		t.Fatalf("runtime = %+v, want %+v", resolved.Runtime, runtime)
	}
	if resolved.Runtime.StickerProactiveCooldown != 0 {
		t.Fatalf("a zero cooldown must stay zero")
	}
	if !resolved.ImageRecognitionEnabled {
		t.Fatalf("global image recognition must apply")
	}

	got, err := svc.ResolveRuntime(ctx)
	if err != nil || !got.Equal(runtime) {
		t.Fatalf("ResolveRuntime = %+v, %v", got, err)
	}
}

func TestResolveChatConfigDefaultsMissingRuntime(t *testing.T) {
	svc := NewService(&stubStore{}, nil, nil)

	resolved, err := svc.ResolveChatConfig(context.Background(), 0)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !resolved.Runtime.Equal(DefaultRuntimeSettings()) {
		t.Fatalf("missing runtime must resolve to the defaults, got %+v", resolved.Runtime)
	}
}

func TestChatOverridesImageRecognition(t *testing.T) {
	off := false
	store := &stubStore{
		global:    GlobalSettings{ImageRecognitionEnabled: true},
		chat:      ChatSettings{ImageRecognitionEnabled: &off},
		chatFound: true,
	}

	resolved, err := NewService(store, nil, nil).ResolveChatConfig(context.Background(), 123)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.ImageRecognitionEnabled {
		t.Fatalf("the chat override must win")
	}
}
