package adminconfig

import (
	"context"
	"testing"
)

// The effective recognition switch needs the selected recognizer to be
// available: a MiniMax selection without a usable key turns recognition off
// for every chat, whatever the stored switches say.
func TestResolvedImageRecognitionNeedsAnAvailableRecognizer(t *testing.T) {
	t.Parallel()

	on, off := true, false
	runtime := DefaultRuntimeSettings()
	runtime.ImageRecognizer = RecognizerMiniMaxVLM
	store := &stubStore{global: GlobalSettings{ImageRecognitionEnabled: true, Runtime: &runtime}}
	svc := NewService(store, nil, nil)
	svc.SetRecognizerAvailability(func(name string) bool { return name == RecognizerOpenAICompat })

	resolve := func(chat *bool) bool {
		t.Helper()
		store.chat, store.chatFound = ChatSettings{ImageRecognitionEnabled: chat}, chat != nil
		resolved, err := svc.ResolveChatConfig(context.Background(), 42)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		return resolved.ImageRecognitionEnabled
	}

	if resolve(nil) || resolve(&on) {
		t.Fatal("an unavailable recognizer must turn recognition off")
	}
	global, err := svc.ResolveChatConfig(context.Background(), 0)
	if err != nil || global.ImageRecognitionEnabled {
		t.Fatalf("the global scope must be off too: %+v, %v", global.ImageRecognitionEnabled, err)
	}

	runtime.ImageRecognizer = RecognizerOpenAICompat
	if !resolve(nil) {
		t.Fatal("an available recognizer keeps the global switch")
	}
	if resolve(&off) {
		t.Fatal("the chat override still turns recognition off")
	}
}

// Summarize and image recognition have no route of their own: unset, they
// use the global chat model, never a chat's override.
func TestResolvedFeatureModelsFallBackToTheGlobalChatModel(t *testing.T) {
	t.Parallel()

	store := &stubStore{
		global:    GlobalSettings{ChatModel: "global-chat"},
		chat:      ChatSettings{ChatModel: "chat-override"},
		chatFound: true,
	}
	svc := NewService(store, nil, nil)

	resolved, err := svc.ResolveChatConfig(context.Background(), 42)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.SummarizeModel != "global-chat" || resolved.ImageRecognitionModel != "global-chat" {
		t.Fatalf("fallbacks = %q, %q, want the global chat model", resolved.SummarizeModel, resolved.ImageRecognitionModel)
	}

	store.global.SummarizeModel, store.global.ImageRecognitionModel = "summary", "vision"
	resolved, err = svc.ResolveChatConfig(context.Background(), 42)
	if err != nil || resolved.SummarizeModel != "summary" || resolved.ImageRecognitionModel != "vision" {
		t.Fatalf("selected models must win: %q, %q, %v", resolved.SummarizeModel, resolved.ImageRecognitionModel, err)
	}

	store.global = GlobalSettings{}
	resolved, err = svc.ResolveChatConfig(context.Background(), 42)
	if err != nil || resolved.SummarizeModel != "" || resolved.ImageRecognitionModel != "" {
		t.Fatalf("no chat model leaves both unset: %q, %q, %v", resolved.SummarizeModel, resolved.ImageRecognitionModel, err)
	}
}

// The decision-time recognition switch resolves like every other tri-state
// setting: the chat override, else the global default, off by default.
func TestResolvedDescribeImagesBeforeDeciding(t *testing.T) {
	t.Parallel()

	on, off := true, false
	store := &stubStore{}
	svc := NewService(store, nil, nil)

	resolve := func(global bool, chat *bool) bool {
		t.Helper()
		store.global = GlobalSettings{DescribeImagesBeforeDeciding: global}
		store.chat, store.chatFound = ChatSettings{DescribeImagesBeforeDeciding: chat}, chat != nil
		resolved, err := svc.ResolveChatConfig(context.Background(), 42)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		return resolved.DescribeImagesBeforeDeciding
	}

	if resolve(false, nil) {
		t.Fatal("the switch must be off by default")
	}
	if !resolve(true, nil) {
		t.Fatal("a chat without an override inherits the global switch")
	}
	if !resolve(false, &on) {
		t.Fatal("the chat override turns the switch on")
	}
	if resolve(true, &off) {
		t.Fatal("the chat override turns the switch off")
	}
}
