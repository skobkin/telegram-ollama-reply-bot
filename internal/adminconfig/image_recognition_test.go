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
