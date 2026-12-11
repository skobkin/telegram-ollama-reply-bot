package interactivity

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/systemone"
)

// TestDeriveActivity pins the transient participation metadata: unknown
// never becomes a fabricated zero, and the recent window is inclusive.
func TestDeriveActivity(t *testing.T) {
	now := testTime()

	t.Run("no bot message reads as unknown", func(t *testing.T) {
		activity := deriveActivity([]state.Message{
			{MessageID: 1, Name: "A", CreatedAt: now.Add(-time.Minute)},
			{MessageID: 2, Name: "B", CreatedAt: now.Add(-30 * time.Second)},
		}, 999, now)
		if activity.TimeSinceBotParticipation != "unknown" ||
			activity.MessagesSinceBotParticipation != "unknown" ||
			activity.BotSpokeRecently != "unknown" ||
			activity.BotReactedRecently != "unknown" {
			t.Fatalf("expected all-unknown activity, got %+v", activity)
		}
	})

	t.Run("bot message yields durations and counts", func(t *testing.T) {
		activity := deriveActivity([]state.Message{
			{MessageID: 1, Name: "A", CreatedAt: now.Add(-2 * time.Hour)},
			{MessageID: 2, IsMe: true, Name: "Ada", CreatedAt: now.Add(-90 * time.Minute)},
			{MessageID: 3, Name: "B", CreatedAt: now.Add(-time.Minute)},
			{MessageID: 4, Name: "C", CreatedAt: now.Add(-30 * time.Second)},
		}, 999, now)
		if activity.TimeSinceBotParticipation != "1h30m0s" {
			t.Fatalf("unexpected since duration %q", activity.TimeSinceBotParticipation)
		}
		if activity.MessagesSinceBotParticipation != "2" {
			t.Fatalf("unexpected message count %q", activity.MessagesSinceBotParticipation)
		}
		if activity.BotSpokeRecently != "no" {
			t.Fatalf("90m ago must not count as recent, got %q", activity.BotSpokeRecently)
		}
	})

	t.Run("recent participation boundary is inclusive", func(t *testing.T) {
		exactly := deriveActivity([]state.Message{
			{MessageID: 1, IsMe: true, CreatedAt: now.Add(-recentParticipationWindow)},
		}, 999, now)
		if exactly.BotSpokeRecently != "yes" {
			t.Fatalf("participation exactly at the window must count as recent, got %q", exactly.BotSpokeRecently)
		}
	})

	t.Run("reaction-only participation drives the shared metadata", func(t *testing.T) {
		activity := deriveActivity([]state.Message{
			{MessageID: 1, Name: "A", CreatedAt: now.Add(-3 * time.Minute), Reactions: []state.Reaction{
				{UserID: 999, Name: "Ada", Emoji: "👍", UpdatedAt: now.Add(-2 * time.Minute)},
			}},
			{MessageID: 2, Name: "B", CreatedAt: now.Add(-time.Minute)},
		}, 999, now)
		if activity.TimeSinceBotParticipation != "2m0s" {
			t.Fatalf("reaction timestamp must drive participation time, got %q", activity.TimeSinceBotParticipation)
		}
		if activity.MessagesSinceBotParticipation != "1" {
			t.Fatalf("messages after the reaction event must be counted, got %q", activity.MessagesSinceBotParticipation)
		}
		if activity.BotSpokeRecently != "unknown" {
			t.Fatalf("no bot message must leave speaking unknown, got %q", activity.BotSpokeRecently)
		}
		if activity.BotReactedRecently != "yes" {
			t.Fatalf("recent bot reaction must be reported, got %q", activity.BotReactedRecently)
		}
	})

	t.Run("mixed participation takes the later event but keeps speaking distinct", func(t *testing.T) {
		activity := deriveActivity([]state.Message{
			{MessageID: 1, IsMe: true, Name: "Ada", CreatedAt: now.Add(-20 * time.Minute)},
			{MessageID: 2, Name: "B", CreatedAt: now.Add(-time.Minute), Reactions: []state.Reaction{
				{UserID: 999, Name: "Ada", Emoji: "🔥", UpdatedAt: now.Add(-30 * time.Second)},
			}},
		}, 999, now)
		if activity.TimeSinceBotParticipation != "30s" {
			t.Fatalf("the later event (the reaction) must drive participation, got %q", activity.TimeSinceBotParticipation)
		}
		if activity.MessagesSinceBotParticipation != "0" {
			t.Fatalf("reaction on the last message must leave no messages after, got %q", activity.MessagesSinceBotParticipation)
		}
		if activity.BotSpokeRecently != "no" {
			t.Fatalf("a 20m-old message must not count as recent speaking, got %q", activity.BotSpokeRecently)
		}
		if activity.BotReactedRecently != "yes" {
			t.Fatalf("recent reaction must be reported, got %q", activity.BotReactedRecently)
		}
	})

	t.Run("delayed reaction on an older message counts only later arrivals", func(t *testing.T) {
		// The bot reacted to A only after B and C had already arrived: those
		// existed before the bot acted and must not count as messages since
		// participation, even though they sit after A's position.
		activity := deriveActivity([]state.Message{
			{MessageID: 1, Name: "A", CreatedAt: now.Add(-5 * time.Minute), Reactions: []state.Reaction{
				{UserID: 999, Name: "Ada", Emoji: "👍", UpdatedAt: now.Add(-30 * time.Second)},
			}},
			{MessageID: 2, Name: "B", CreatedAt: now.Add(-time.Minute)},
			{MessageID: 3, Name: "C", CreatedAt: now.Add(-45 * time.Second)},
		}, 999, now)
		if activity.TimeSinceBotParticipation != "30s" {
			t.Fatalf("the reaction event time must drive participation, got %q", activity.TimeSinceBotParticipation)
		}
		if activity.MessagesSinceBotParticipation != "0" {
			t.Fatalf("messages that existed before the reaction must not count, got %q", activity.MessagesSinceBotParticipation)
		}
	})

	t.Run("same-second message after a bot reply is counted by position", func(t *testing.T) {
		// The bot reply carries a subsecond timestamp; the user message
		// sent during the same second carries Telegram's whole-second Date,
		// which compares earlier. Arrival order is the only truth: the
		// message appended after the reply counts.
		activity := deriveActivity([]state.Message{
			{MessageID: 1, Name: "A", CreatedAt: now.Add(-3 * time.Minute)},
			{MessageID: 2, IsMe: true, Name: "Ada", CreatedAt: now.Add(-time.Second).Add(500 * time.Millisecond)},
			{MessageID: 3, Name: "B", CreatedAt: now.Add(-time.Second)},
		}, 999, now)
		if activity.MessagesSinceBotParticipation != "1" {
			t.Fatalf("a same-second message appended after the bot reply must count, got %q", activity.MessagesSinceBotParticipation)
		}
	})

	t.Run("reaction second decides ambiguous same-second arrivals", func(t *testing.T) {
		// X sits after the carrying message but its whole-second timestamp
		// places it in an earlier second than the reaction: it provably
		// existed before the bot acted. Y shares the reaction's second and
		// may have arrived either way, so it counts.
		activity := deriveActivity([]state.Message{
			{MessageID: 1, Name: "A", CreatedAt: now.Add(-5 * time.Second), Reactions: []state.Reaction{
				{UserID: 999, Name: "Ada", Emoji: "👍", UpdatedAt: now.Add(-500 * time.Millisecond)},
			}},
			{MessageID: 2, Name: "X", CreatedAt: now.Add(-2 * time.Second)},
			{MessageID: 3, Name: "Y", CreatedAt: now.Add(-time.Second)},
		}, 999, now)
		if activity.MessagesSinceBotParticipation != "1" {
			t.Fatalf("same-second arrivals must count and earlier-second ones must not, got %q", activity.MessagesSinceBotParticipation)
		}
	})

	t.Run("reaction target and provably-earlier bot replies are not counted", func(t *testing.T) {
		// The reaction lands within its target's creation second: the
		// target itself demonstrably precedes the reaction, as does the bot
		// reply B whose subsecond stamp is earlier than the reaction
		// instant, even though both sit at or after the target's position.
		// The whole-second entry C shares the reaction's second and counts
		// as ambiguous.
		activity := deriveActivity([]state.Message{
			{MessageID: 1, Name: "A", CreatedAt: now.Add(-10 * time.Second), Reactions: []state.Reaction{
				{UserID: 999, Name: "Ada", Emoji: "👍", UpdatedAt: now.Add(-500 * time.Millisecond)},
			}},
			{MessageID: 2, IsMe: true, Name: "Ada", CreatedAt: now.Add(-700 * time.Millisecond)},
			{MessageID: 3, Name: "C", CreatedAt: now.Add(-time.Second)},
		}, 999, now)
		if activity.TimeSinceBotParticipation != "1s" {
			t.Fatalf("the reaction event time must drive participation, got %q", activity.TimeSinceBotParticipation)
		}
		if activity.MessagesSinceBotParticipation != "1" {
			t.Fatalf("target and provably-earlier replies must not count, ambiguous same-second arrivals must, got %q", activity.MessagesSinceBotParticipation)
		}

		// A one-message snapshot with a within-second reaction must count
		// nothing: the target existed before the reaction attached to it.
		single := deriveActivity([]state.Message{
			{MessageID: 7, Name: "A", CreatedAt: now, Reactions: []state.Reaction{
				{UserID: 999, Name: "Ada", Emoji: "👍", UpdatedAt: now.Add(500 * time.Millisecond)},
			}},
		}, 999, now)
		if single.MessagesSinceBotParticipation != "0" {
			t.Fatalf("the reaction's own target must never count, got %q", single.MessagesSinceBotParticipation)
		}
	})

	t.Run("reactions from other participants are not bot participation", func(t *testing.T) {
		activity := deriveActivity([]state.Message{
			{MessageID: 1, Name: "A", CreatedAt: now.Add(-time.Minute), Reactions: []state.Reaction{
				{UserID: 42, Name: "Mallory", Emoji: "👍", UpdatedAt: now.Add(-30 * time.Second)},
			}},
		}, 999, now)
		if activity.TimeSinceBotParticipation != "unknown" || activity.BotReactedRecently != "unknown" {
			t.Fatalf("other users' reactions must not count as bot participation, got %+v", activity)
		}
	})

	t.Run("missing reaction timestamp falls back to the message time", func(t *testing.T) {
		activity := deriveActivity([]state.Message{
			{MessageID: 1, Name: "A", CreatedAt: now.Add(-4 * time.Minute), Reactions: []state.Reaction{
				{UserID: 999, Name: "Ada", Emoji: "👍"},
			}},
		}, 999, now)
		if activity.TimeSinceBotParticipation != "4m0s" {
			t.Fatalf("zero UpdatedAt must fall back to the carrying message time, got %q", activity.TimeSinceBotParticipation)
		}
		if activity.BotReactedRecently != "yes" {
			t.Fatalf("reaction within the window must be reported, got %q", activity.BotReactedRecently)
		}
	})
}

// TestHistoryEntryFor pins sender attribution and data rendering.
func TestHistoryEntryFor(t *testing.T) {
	bot := state.Message{IsMe: true, Name: "Ada", Text: "hello", Image: "a cat on a sofa"}
	entry := historyEntryFor(bot, 999)
	if entry.Sender != "Ada (the bot)" || !entry.FromBot || entry.Image != "a cat on a sofa" {
		t.Fatalf("bot entry rendering wrong: %+v", entry)
	}

	unnamed := state.Message{Text: "hi", HasImage: true}
	entry = historyEntryFor(unnamed, 999)
	if entry.Sender != "unknown" {
		t.Fatalf("nameless author must fall back to unknown, got %q", entry.Sender)
	}
	if entry.Image != "[image attached]" {
		t.Fatalf("unhydrated image must render the placeholder, got %q", entry.Image)
	}

	replier := state.Message{
		Name:    "Dana",
		Text:    "agreed",
		ReplyTo: &state.Message{Name: "Ivan", Text: "original thought"},
	}
	entry = historyEntryFor(replier, 999)
	if entry.ReplyingTo != "Ivan: original thought" {
		t.Fatalf("reply attribution wrong: %q", entry.ReplyingTo)
	}
}

// TestHistoryEntryRendersAttachments pins that non-text messages are visible
// to the decision engine: attachment-only entries are not blank, captions stay,
// and a reply to an attachment message names what was replied to.
func TestHistoryEntryRendersAttachments(t *testing.T) {
	poll := state.Message{Name: "Ada", IsMe: true, Attachment: &state.Attachment{Kind: state.AttachmentPoll, Label: `"Dinner?" — Pizza / Sushi`}}

	entry := historyEntryFor(poll, 999)
	if entry.Text != `[Poll: "Dinner?" — Pizza / Sushi]` || !entry.FromBot {
		t.Fatalf("attachment-only bot entry wrong: %+v", entry)
	}

	captioned := state.Message{Name: "Dana", Text: "listen", Attachment: &state.Attachment{Kind: state.AttachmentVoice, Label: "0:12"}}
	if entry := historyEntryFor(captioned, 999); entry.Text != "[Voice: 0:12] listen" {
		t.Fatalf("captioned entry wrong: %q", entry.Text)
	}

	reply := state.Message{Name: "Dana", Text: "pizza!", ReplyTo: &poll}
	if entry := historyEntryFor(reply, 999); entry.ReplyingTo != `Ada (the bot): [Poll: "Dinner?" — Pizza / Sushi]` {
		t.Fatalf("reply to an attachment must name it: %q", entry.ReplyingTo)
	}

	if entry := historyEntryFor(state.Message{Name: "Dana", Text: "plain"}, 999); entry.Text != "plain" {
		t.Fatalf("plain text must be unchanged: %q", entry.Text)
	}
}

// TestHistoryEntryRendersReactions pins reaction rendering with actor
// attribution: bot-authored reactions are marked, other participants' are
// not, and the target entry renders them identically.
func TestHistoryEntryRendersReactions(t *testing.T) {
	message := state.Message{
		Name: "Dana",
		Text: "worth reacting to",
		Reactions: []state.Reaction{
			{UserID: 999, Name: "Ada", Username: "adabot", Emoji: "🔥", UpdatedAt: testTime()},
			{UserID: 42, Name: "Mallory", Emoji: "👍", UpdatedAt: testTime()},
			{UserID: 7, Username: "no_name", Emoji: "🎉", UpdatedAt: testTime()},
		},
	}

	entry := historyEntryFor(message, 999)
	if len(entry.Reactions) != 3 {
		t.Fatalf("all reactions must render, got %d", len(entry.Reactions))
	}
	if !entry.Reactions[0].ByBot || entry.Reactions[0].By != "Ada (the bot)" || entry.Reactions[0].Emoji != "🔥" {
		t.Fatalf("bot reaction attribution wrong: %+v", entry.Reactions[0])
	}
	if entry.Reactions[1].ByBot || entry.Reactions[1].By != "Mallory" {
		t.Fatalf("other users' reactions must not be bot-attributed: %+v", entry.Reactions[1])
	}
	if entry.Reactions[2].ByBot || entry.Reactions[2].By != "no_name" {
		t.Fatalf("username fallback wrong: %+v", entry.Reactions[2])
	}

	// Zero bot ID disables bot attribution entirely (no false positives).
	entry = historyEntryFor(message, 0)
	for _, reaction := range entry.Reactions {
		if reaction.ByBot {
			t.Fatalf("zero bot id must disable attribution, got %+v", reaction)
		}
	}
	if entry.Reactions[0].By != "Ada" {
		t.Fatalf("unattributed bot reaction keeps its name, got %q", entry.Reactions[0].By)
	}
}

// TestBuildDecisionStateTargetExclusion pins that the target renders exactly
// once even though the history snapshot already contains it.
func TestBuildDecisionStateTargetExclusion(t *testing.T) {
	input := testInput()
	stateBody, err := json.Marshal(buildDecisionState(input, testTarget(), "persona", testHistory()))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if got := strings.Count(string(stateBody), markerText); got != 1 {
		t.Fatalf("target must appear exactly once, got %d: %s", got, stateBody)
	}
	// The other history messages stay, the target is not duplicated into
	// the history array.
	if !strings.Contains(string(stateBody), "earlier message one") {
		t.Fatalf("history must keep the non-target messages: %s", stateBody)
	}
}

// composerFixture builds the fixed decision state used by the budget tests:
// a 200-byte summary, six 120-byte history messages, and mandatory sections.
func composerFixture() decisionState {
	persona := strings.Repeat("p", 300)
	instructions := strings.Repeat("i", 100)

	history := make([]historyEntry, 0, 6)
	for range 6 {
		history = append(history, historyEntry{Sender: "U", Text: strings.Repeat("m", 120)})
	}

	return decisionState{
		Persona:        persona,
		Instructions:   instructions,
		UntrustedNote:  historyNote,
		Activity:       activity{TimeSinceBotParticipation: "unknown", MessagesSinceBotParticipation: "unknown", BotSpokeRecently: "unknown"},
		EarlierSummary: strings.Repeat("s", 200),
		History:        history,
		Target:         historyEntry{Sender: "Dana", Text: strings.Repeat("t", 150)},
	}
}

// TestRequestComposerBudget pins the drop-oldest composition order with
// runtime-measured budgets: the earlier summary goes first, then history at
// message boundaries; persona, instructions, and the target are never
// truncated.
func TestRequestComposerBudget(t *testing.T) {
	questions := rubricQuestions()
	model := "laya"

	serialized := func(state decisionState) int {
		t.Helper()
		body, err := json.Marshal(systemone.Request{Model: model, State: state, Questions: questions})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}

		return len(body)
	}

	t.Run("one byte over the full request drops only the summary", func(t *testing.T) {
		stateIn := composerFixture()
		fullLen := serialized(stateIn)

		composer := requestComposer{budget: int64(fullLen - 1), persona: stateIn.Persona, state: stateIn, questions: questions}
		req, err := composer.request(model)
		if err != nil {
			t.Fatalf("compose: %v", err)
		}
		composed := req.State.(decisionState)
		if composed.EarlierSummary != "" {
			t.Fatalf("summary must drop before any history message")
		}
		if len(composed.History) != 6 {
			t.Fatalf("history must survive the summary-only drop, got %d messages", len(composed.History))
		}
	})

	t.Run("tight budget drops oldest messages at boundaries", func(t *testing.T) {
		stateIn := composerFixture()
		stateNoSummary := stateIn
		stateNoSummary.EarlierSummary = ""
		noSummaryLen := serialized(stateNoSummary)

		composer := requestComposer{budget: int64(noSummaryLen - 1), persona: stateIn.Persona, state: stateIn, questions: questions}
		req, err := composer.request(model)
		if err != nil {
			t.Fatalf("compose: %v", err)
		}
		composed := req.State.(decisionState)
		if composed.EarlierSummary != "" {
			t.Fatalf("summary must drop first")
		}
		if len(composed.History) >= 6 {
			t.Fatalf("history must drop oldest first until the request fits, got %d", len(composed.History))
		}
		// Message boundaries stay intact: the kept entries are the newest
		// ones, undivided.
		for _, entry := range composed.History {
			if entry.Text != strings.Repeat("m", 120) {
				t.Fatalf("messages must drop whole, got %+v", entry)
			}
		}
		if composed.Target.Text != stateIn.Target.Text || composed.Persona != stateIn.Persona || composed.Instructions != stateIn.Instructions {
			t.Fatalf("mandatory sections must never be truncated")
		}
	})

	t.Run("budget fits only the mandatory sections", func(t *testing.T) {
		stateIn := composerFixture()
		mandatory := stateIn
		mandatory.EarlierSummary = ""
		mandatory.History = nil
		mandatoryLen := serialized(mandatory)

		composer := requestComposer{budget: int64(mandatoryLen), persona: stateIn.Persona, state: stateIn, questions: questions}
		req, err := composer.request(model)
		if err != nil {
			t.Fatalf("compose: %v", err)
		}
		composed := req.State.(decisionState)
		if len(composed.History) != 0 || composed.EarlierSummary != "" {
			t.Fatalf("history and summary must drop entirely, got %d messages and summary %q", len(composed.History), composed.EarlierSummary)
		}
		if composed.Target.Text == "" || composed.Persona == "" {
			t.Fatalf("mandatory sections must survive")
		}
	})

	t.Run("one byte under the mandatory length fails closed", func(t *testing.T) {
		stateIn := composerFixture()
		mandatory := stateIn
		mandatory.EarlierSummary = ""
		mandatory.History = nil
		mandatoryLen := serialized(mandatory)

		composer := requestComposer{budget: int64(mandatoryLen - 1), persona: stateIn.Persona, state: stateIn, questions: questions}
		req, err := composer.request(model)
		if !errors.Is(err, ErrContextTooLarge) {
			t.Fatalf("expected ErrContextTooLarge, got %v", err)
		}
		if req.Model != "" || req.State != nil {
			t.Fatalf("no request may be returned on fail-closed")
		}
	})
}

// TestRequestComposerFailClosed pins the fail-closed outcome for an
// oversized mandatory input (a 22 KB synthetic persona against a small
// budget): a typed, content-free error, no request.
func TestRequestComposerFailClosed(t *testing.T) {
	persona := strings.Repeat("X", 22*1024) // synthetic large persona
	input := DecisionInput{Instructions: "stay terse"}
	stateIn := buildDecisionState(input, state.Message{}, persona, HistorySnapshot{})

	composer := requestComposer{
		budget:    4 * 1024,
		persona:   persona,
		state:     stateIn,
		questions: rubricQuestions(),
	}

	req, err := composer.request("laya")
	if err == nil {
		t.Fatalf("oversized mandatory input must fail closed")
	}
	if !errors.Is(err, ErrContextTooLarge) {
		t.Fatalf("expected ErrContextTooLarge, got %v", err)
	}
	if req.Model != "" || req.State != nil {
		t.Fatalf("no request may be returned on fail-closed")
	}
	if strings.Contains(err.Error(), "XXXX") {
		t.Fatalf("fail-closed error must stay content-free, got %q", err.Error())
	}
}

// TestHistoryEntryRendersTheRepliedToPicture pins that the description of the
// replied-to picture reaches the decision model once it exists, shows a
// placeholder while it does not, stays within its cap, and is absent for a
// reply to a text message.
func TestHistoryEntryRendersTheRepliedToPicture(t *testing.T) {
	reply := func(replied state.Message) state.Message {
		return state.Message{Name: "Dana", Text: "nice", ReplyTo: &replied}
	}
	meta := &state.ImageMeta{FileID: "f"}

	described := historyEntryFor(reply(state.Message{Name: "Ivan", HasImage: true, ImageMeta: meta, Image: "a red bicycle"}), 999)
	if described.ReplyingToImage != "a red bicycle" {
		t.Fatalf("described picture: %q", described.ReplyingToImage)
	}

	pending := historyEntryFor(reply(state.Message{Name: "Ivan", HasImage: true, ImageMeta: meta}), 999)
	if pending.ReplyingToImage != "[image attached]" {
		t.Fatalf("undescribed picture: %q", pending.ReplyingToImage)
	}

	text := historyEntryFor(reply(state.Message{Name: "Ivan", Text: "words"}), 999)
	if text.ReplyingToImage != "" {
		t.Fatalf("a text-only reply target has no picture: %q", text.ReplyingToImage)
	}

	long := historyEntryFor(reply(state.Message{Name: "Ivan", HasImage: true, ImageMeta: meta, Image: strings.Repeat("é", replyToImageLimit+500)}), 999)
	if got := len([]rune(long.ReplyingToImage)); got != replyToImageLimit+1 || !strings.HasSuffix(long.ReplyingToImage, "…") {
		t.Fatalf("a long description is cut to %d runes plus an ellipsis, got %d runes", replyToImageLimit, got)
	}

	encoded, err := json.Marshal(described)
	if err != nil || !strings.Contains(string(encoded), `"replying_to_image_description":"a red bicycle"`) {
		t.Fatalf("encoded entry: %s (%v)", encoded, err)
	}
}
