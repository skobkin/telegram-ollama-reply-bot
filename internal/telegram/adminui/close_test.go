package adminui

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	core "telegram-ollama-reply-bot/internal/adminui"
)

// deletedMessageIDs lists the message_id of every deleteMessage request.
func (f *fakeAdminAPI) deletedMessageIDs() []int {
	var ids []int
	for _, request := range f.requestsOf("deleteMessage") {
		var params struct {
			MessageID int `json:"message_id"`
		}
		if err := json.Unmarshal([]byte(request.Body), &params); err == nil {
			ids = append(ids, params.MessageID)
		}
	}

	return ids
}

func (f *fakeAdminAPI) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	methods := make([]string, 0, len(f.requests))
	for _, request := range f.requests {
		methods = append(methods, request.Method)
	}

	return methods
}

func waitEntered(t *testing.T, entered <-chan struct{}) {
	t.Helper()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the gated request never reached the API")
	}
}

func TestCloseDeletesTheMenuAndStopsRecreation(t *testing.T) {
	h := newHarness(t)
	menu := int(h.open(t))

	h.tap(t, core.VerbClose)

	if got := h.api.deletedMessageIDs(); !slices.Equal(got, []int{menu}) {
		t.Fatalf("deleted %v, want the menu %d", got, menu)
	}
	if h.manager.Session(testAdmin) != nil {
		t.Fatal("close must remove the session")
	}

	h.publishMessageSent(testAdmin)
	time.Sleep(quietElapse)
	if got := h.keyboardSends(); got != 1 {
		t.Fatalf("a closed menu must not come back, got %d menu sends", got)
	}
}

func TestCloseReplacesAMenuTelegramWillNotDelete(t *testing.T) {
	h := newHarness(t)
	menu := int(h.open(t))
	h.api.mu.Lock()
	h.api.failMethods["deleteMessage"] = errors.New("message can't be deleted")
	h.api.mu.Unlock()

	h.tap(t, core.VerbClose)

	edit := h.api.lastBodyJSON("editMessageText")
	if edit == nil || lastJSONText(edit) != "Menu closed." {
		t.Fatalf("expected the menu to be replaced, got %v", edit)
	}
	if id, _ := edit["message_id"].(float64); int(id) != menu {
		t.Fatalf("edited %v, want %d", edit["message_id"], menu)
	}
	if _, ok := edit["reply_markup"]; ok {
		t.Fatalf("the replaced menu must carry no buttons: %v", edit["reply_markup"])
	}
}

func TestCloseDeletesAnExpiredMenu(t *testing.T) {
	h := newHarness(t)
	menu := int(h.open(t))
	h.clock.Advance(core.SessionTTL + time.Minute)

	h.deliver(t, callbackUpdate(testAdmin, menu, core.EncodeAction(core.VerbClose, 1)))

	if got := h.api.deletedMessageIDs(); !slices.Equal(got, []int{menu}) {
		t.Fatalf("deleted %v, want %d", got, menu)
	}
}

func TestCloseOnAnOldMenuKeepsTheCurrentSession(t *testing.T) {
	h := newHarness(t)
	h.open(t)

	h.deliver(t, callbackUpdate(testAdmin, 9999, core.EncodeAction(core.VerbClose, 1)))

	if got := h.api.deletedMessageIDs(); !slices.Equal(got, []int{9999}) {
		t.Fatalf("deleted %v, want only the pressed message", got)
	}
	if h.manager.Session(testAdmin) == nil {
		t.Fatal("the current session must survive")
	}
}

func TestCloseWaitsForAnInFlightRender(t *testing.T) {
	h := newHarness(t)
	menu := int(h.open(t))
	session := h.manager.Session(testAdmin)
	seq := session.Seq

	entered, release := h.api.armGate("editMessageText")
	navigated := make(chan struct{})
	go func() {
		defer close(navigated)
		h.deliver(t, callbackUpdate(testAdmin, menu, core.EncodeAction(core.VerbCatalog, seq, "1")))
	}()
	waitEntered(t, entered)

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		h.deliver(t, callbackUpdate(testAdmin, menu, core.EncodeAction(core.VerbClose, seq)))
	}()
	h.waitFor(t, "session removal", func() bool { return h.manager.Session(testAdmin) == nil })
	time.Sleep(quietElapse)
	if got := h.api.callCount("deleteMessage"); got != 0 {
		t.Fatal("the delete must not overtake the edit in flight")
	}

	close(release)
	<-navigated
	<-closed

	methods := h.api.methods()
	if slices.Index(methods, "deleteMessage") < slices.Index(methods, "editMessageText") {
		t.Fatalf("delete must follow the edit: %v", methods)
	}
	if got := h.keyboardSends(); got != 1 {
		t.Fatalf("no menu may be re-sent, got %d", got)
	}
}

func TestCloseRemovesAPromptStillBeingSent(t *testing.T) {
	h := newHarness(t)
	menu := int(h.open(t))
	h.tap(t, core.VerbGlobalSet)
	seq := h.manager.Session(testAdmin).Seq

	entered, release := h.api.armGate("sendMessage")
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		h.deliver(t, callbackUpdate(testAdmin, menu, core.EncodeAction(core.VerbString, seq, "lg")))
	}()
	waitEntered(t, entered)

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		h.deliver(t, callbackUpdate(testAdmin, menu, core.EncodeAction(core.VerbClose, seq)))
	}()
	h.waitFor(t, "session removal", func() bool { return h.manager.Session(testAdmin) == nil })

	close(release)
	<-asked
	<-closed

	prompt := int(h.api.lastSendMessageID())
	if got := h.api.deletedMessageIDs(); !slices.Contains(got, prompt) || !slices.Contains(got, menu) {
		t.Fatalf("deleted %v, want the menu %d and the prompt %d", got, menu, prompt)
	}
}

func TestCloseRemovesAPickerStillBeingSent(t *testing.T) {
	h := newHarness(t)
	menu := int(h.open(t))
	seq := h.manager.Session(testAdmin).Seq

	entered, release := h.api.armGate("sendMessage")
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		h.deliver(t, callbackUpdate(testAdmin, menu, core.EncodeAction(core.VerbCatalog, seq, "a")))
	}()
	waitEntered(t, entered)
	picker := int(h.api.lastSendMessageID()) + 1

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		h.deliver(t, callbackUpdate(testAdmin, menu, core.EncodeAction(core.VerbClose, h.manager.Session(testAdmin).Seq)))
	}()
	h.waitFor(t, "session removal", func() bool { return h.manager.Session(testAdmin) == nil })

	close(release)
	<-asked
	<-closed

	if got := h.api.deletedMessageIDs(); !slices.Contains(got, picker) || !slices.Contains(got, menu) {
		t.Fatalf("deleted %v, want the menu %d and the picker message %d", got, menu, picker)
	}
}

func TestCloseDuringRecreationLeavesNoMenu(t *testing.T) {
	h := newHarness(t)
	menu := int(h.open(t))
	seq := h.manager.Session(testAdmin).Seq

	entered, release := h.api.armGate("sendMessage")
	h.publishMessageSent(testAdmin)
	waitEntered(t, entered)

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		h.deliver(t, callbackUpdate(testAdmin, menu, core.EncodeAction(core.VerbClose, seq)))
	}()
	h.waitFor(t, "session removal", func() bool { return h.manager.Session(testAdmin) == nil })

	close(release)
	<-closed

	h.waitFor(t, "both menu messages deleted", func() bool {
		deleted := h.api.deletedMessageIDs()

		return slices.Contains(deleted, menu) && slices.Contains(deleted, int(h.api.lastSendMessageID()))
	})
}

func TestCloseDoesNotReplaceAnAlreadyDeletedMenu(t *testing.T) {
	h := newHarness(t)
	h.open(t)
	h.api.mu.Lock()
	h.api.failMethods["deleteMessage"] = errors.New("Bad Request: message to delete not found")
	h.api.mu.Unlock()

	h.tap(t, core.VerbClose)

	if got := h.api.callCount("editMessageText"); got != 0 {
		t.Fatalf("a deleted menu must not be edited, got %d edits", got)
	}
}
