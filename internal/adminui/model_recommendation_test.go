package adminui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const recommendationNote = "Recommended for proactive participation"

// pickerLabels returns the labels of the model buttons, in rendered order.
func pickerLabels(screen *Screen) []string {
	var labels []string
	for _, row := range screen.Rows {
		for _, button := range row {
			if strings.Contains(button.Data, ":"+string(VerbModelPick)+":") {
				labels = append(labels, button.Label)
			}
		}
	}

	return labels
}

func mixedSystemOneList() []string {
	return []string{"zeta", "d1-omni-600m", "LiquidAI/d1-2B-GGUF:Q8_0", "d1-2b", "alpha"}
}

func TestSystemOnePickerRecommendsD1TwoB(t *testing.T) {
	discovery := &stubDiscovery{models: mixedSystemOneList()}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	store.global.SystemOneModel = "laya" // seeded, not a recorded write
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "so")
	built := tap(t, c, session, VerbModelList, "so").Render.Built

	want := []string{"⭐ LiquidAI/d1-2B-GGUF:Q8_0", "⭐ d1-2b", "alpha", "d1-omni-600m", "zeta"}
	if got := pickerLabels(built); !slices.Equal(got, want) {
		t.Fatalf("labels = %q, want %q", got, want)
	}
	if !strings.Contains(built.Text, recommendationNote) {
		t.Fatalf("editor must explain the marker: %q", built.Text)
	}
	if !strings.Contains(screenButtons(built), "✏️ Enter model ID…") {
		t.Fatalf("manual entry must stay available: %q", screenButtons(built))
	}

	// Discovering a recommended model persists and activates nothing.
	store.assertCalls(t)
	if !strings.Contains(built.Text, "Current: laya") {
		t.Fatalf("the explicit selection must stay: %q", built.Text)
	}

	// Picks resolve against the rendered order and keep the exact ID.
	tap(t, c, session, VerbModelPick, "so", "0")
	tap(t, c, session, VerbModelPick, "so", "2")
	store.assertCalls(t,
		"SetGlobalField:systemone_model=LiquidAI/d1-2B-GGUF:Q8_0",
		"SetGlobalField:systemone_model=alpha")

	// Clear/unset keeps its meaning with a recommended model on offer.
	tap(t, c, session, VerbClearGlobal, "so")
	if store.global.SystemOneModel != "" {
		t.Fatalf("clear must leave the model unset, got %q", store.global.SystemOneModel)
	}
}

func TestSystemOnePickerRecommendationInChatScope(t *testing.T) {
	discovery := &stubDiscovery{models: mixedSystemOneList()}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	tap(t, c, session, VerbCatalog, "1")
	tap(t, c, session, VerbChat, strconv.FormatInt(testGroupID, 10))
	tap(t, c, session, VerbChatSet)
	tap(t, c, session, VerbField, "so")
	tap(t, c, session, VerbModelList, "so")
	store.assertCalls(t) // inheritance untouched by discovery

	built := tap(t, c, session, VerbModelPick, "so", "1").Render.Built
	chat := strconv.FormatInt(testGroupID, 10)
	store.assertCalls(t, "SetChatField:"+chat+":systemone_model=d1-2b")

	if !strings.Contains(screenButtons(built), "Inherit global") {
		t.Fatalf("an override must stay clearable: %q", screenButtons(built))
	}
	tap(t, c, session, VerbClear, "so")
	store.assertCalls(t,
		"SetChatField:"+chat+":systemone_model=d1-2b",
		"ClearChatField:"+chat+":systemone_model")
}

func TestSystemOnePickerPaginationWithRecommendation(t *testing.T) {
	models := []string{"d1-2b"}
	for i := range 12 {
		models = append(models, fmt.Sprintf("a-model-%02d", i))
	}
	discovery := &stubDiscovery{models: models}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "so")
	first := pickerLabels(tap(t, c, session, VerbModelList, "so").Render.Built)
	if len(first) != ModelPickerPageSize || first[0] != "⭐ d1-2b" {
		t.Fatalf("the recommended model must lead page one, got %q", first)
	}

	second := pickerLabels(tap(t, c, session, VerbModelPage, "2").Render.Built)
	if len(second) != 5 || second[0] != "a-model-07" {
		t.Fatalf("unexpected page two: %q", second)
	}
	tap(t, c, session, VerbModelPick, "so", "8")
	store.assertCalls(t, "SetGlobalField:systemone_model=a-model-07")
}

// TestOtherPickersIgnoreSystemOneRecommendation pins that generation,
// summarization and image pickers stay alphabetical and unmarked.
func TestOtherPickersIgnoreSystemOneRecommendation(t *testing.T) {
	for _, code := range []string{"cm", "sm", "iv"} {
		t.Run(code, func(t *testing.T) {
			discovery := &stubDiscovery{models: mixedSystemOneList()}
			c, _ := newDiscoveringController(t, discovery, discovery, discovery)
			session := mustOpen(t, c)

			toFieldEditor(t, c, session, code)
			built := tap(t, c, session, VerbModelList, code).Render.Built

			want := []string{"LiquidAI/d1-2B-GGUF:Q8_0", "alpha", "d1-2b", "d1-omni-600m", "zeta"}
			for i := range want {
				want[i] = truncateRunes(want[i], 24)
			}
			if got := pickerLabels(built); !slices.Equal(got, want) {
				t.Fatalf("labels = %q, want %q", got, want)
			}
			if strings.Contains(built.Text, recommendationNote) {
				t.Fatalf("no recommendation outside System One: %q", built.Text)
			}
		})
	}
}

func TestSystemOnePickerWithoutRecommendedModel(t *testing.T) {
	discovery := &stubDiscovery{models: []string{"laya", "d1-omni-600m"}}
	c, _ := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "so")
	built := tap(t, c, session, VerbModelList, "so").Render.Built

	if got := pickerLabels(built); !slices.Equal(got, []string{"d1-omni-600m", "laya"}) {
		t.Fatalf("labels = %q", got)
	}
	if strings.Contains(built.Text, recommendationNote) || strings.Contains(built.Text, "⭐") {
		t.Fatalf("nothing to recommend: %q", built.Text)
	}
}

func TestSystemOnePickerDiscoveryFailure(t *testing.T) {
	discovery := &stubDiscovery{err: errors.New("backend down")}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "so")
	built := tap(t, c, session, VerbModelList, "so").Render.Built

	if !strings.Contains(built.Text, "enter the model ID manually") {
		t.Fatalf("failure must stay a notice: %q", built.Text)
	}
	if !strings.Contains(screenButtons(built), "✏️ Enter model ID…") {
		t.Fatalf("manual entry must stay available: %q", screenButtons(built))
	}
	store.assertCalls(t)
}

// TestSystemOneManualEntryBesideRecommendation pins that a typed ID is saved
// verbatim even while a recommended model is on offer.
func TestSystemOneManualEntryBesideRecommendation(t *testing.T) {
	discovery := &stubDiscovery{models: mixedSystemOneList()}
	c, store := newDiscoveringController(t, discovery, discovery, discovery)
	session := mustOpen(t, c)

	toFieldEditor(t, c, session, "so")
	tap(t, c, session, VerbModelList, "so")
	if outcome := tap(t, c, session, VerbString, "so"); outcome.Input == nil {
		t.Fatalf("manual entry must request input: %+v", outcome)
	}

	armPending(t, c, 60)
	if _, err := c.HandleReply(context.Background(), testAdminID, ReplyInput{
		ReplyToMsgID: 60, TextAvailable: true, Text: "my-own-Decision-Model", ReplyMsgID: 201,
	}); err != nil {
		t.Fatalf("handle reply: %v", err)
	}
	store.assertCalls(t, "SetGlobalField:systemone_model=my-own-Decision-Model")
}

// TestRecommendedMarkKeepsQuantizationsApart pins that marking an entry does
// not shorten its ID further than an unmarked one.
func TestRecommendedMarkKeepsQuantizationsApart(t *testing.T) {
	code, _ := FieldCode(systemOneModelField)

	short := modelButtonLabel(code, "LiquidAI/d1-2B-GGUF:Q4_0")
	long := modelButtonLabel(code, "LiquidAI/d1-2B-GGUF:Q4_K_M")
	if short == long {
		t.Fatalf("two quantizations share the label %q", short)
	}
}

func TestIsRecommendedSystemOneModel(t *testing.T) {
	recommended := []string{
		"d1-2b",
		"d1-2B",
		"D1-2B",
		"LiquidAI/d1-2B",
		"liquidai/d1-2b",
		"LiquidAI/d1-2B-GGUF",
		"LiquidAI/d1-2B-GGUF:Q8_0",
		"hf.co/LiquidAI/d1-2B-GGUF:Q4_K_M",
		"d1-2b-Q8_0",
		"d1-2B-Q8_0.gguf",
		"d1-2b:q8_0",
		"d1-2b-IQ4_XS",
		"d1-2b-F16",
		"d1-2b-BF16",
	}
	for _, id := range recommended {
		if !isRecommendedSystemOneModel(id) {
			t.Errorf("%q must be recognized as D1 2B", id)
		}
	}

	other := []string{
		"",
		"d1",
		"2b",
		"d1-omni-600m",
		"d1-omni-2b",
		"d1-2b-omni",
		"d1-2b-instruct",
		"d1-20b",
		"d1-2b5",
		"d1-2bx",
		"xd1-2b",
		"my-d1-2b",
		"d11-2b",
		"LiquidAI/d1-Omni-600M",
		"LiquidAI/d1-Omni-2B-GGUF:Q8_0",
		"LiquidAI/LFM2-2B",
		"someone/d1-2B-GGUF",
		"hf.co/d1-2b",
		"/models/d1-2B-Q8_0.gguf",
		" d1-2b",
		"d1-2b ",
		"laya",
	}
	for _, id := range other {
		if isRecommendedSystemOneModel(id) {
			t.Errorf("%q must not be recognized as D1 2B", id)
		}
	}
}
