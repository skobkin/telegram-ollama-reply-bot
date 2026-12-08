package bot

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/systemone"
)

func TestProactiveDecisionIsLogged(t *testing.T) {
	// decisionAnswers pins relevance and contribution at their maximum, so
	// under Talk (low) the base score is 1 minus the intrusion penalty.
	cases := []struct {
		name    string
		profile adminconfig.InteractionProfile
		answers map[string]systemone.Answer
		level   string
		action  string
		reason  string
		scored  bool
	}{
		{"reply", adminconfig.ProfileTalkLow, decisionAnswers(0.0, 0.0, 1.0), "INFO", "reply", "reply", true},
		{"react", adminconfig.ProfileTalkLow, decisionAnswers(0.0, 1.0, 0.0), "INFO", "react", "react", true},
		{"below thresholds", adminconfig.ProfileTalkLow, decisionAnswers(0.0, 0.0, 0.0), "INFO", "ignore", "below_thresholds", true},
		{"intrusion veto", adminconfig.ProfileTalkLow, decisionAnswers(0.9, 1.0, 1.0), "INFO", "ignore", "intrusion_veto", true},
		// A NoOp happens for every message of a chat that never opted in:
		// it stays out of the normal log levels.
		{"profile disabled", adminconfig.ProfileNonInteractive, nil, "DEBUG", "ignore", "profile_disabled", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newProactiveTestBot(t, func(s *adminStoreStub) {
				s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
				s.DefaultInteractionProfile = tc.profile
				s.SystemOneModel = "decision-model"
			})
			logs := &synchronizedBuffer{}
			p.bot.logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			// The action turn is not under test: fail it at construction.
			p.llm.mu.Lock()
			p.llm.buildErr = llm.ErrTemplateProcessing
			p.llm.mu.Unlock()
			stop := p.bot.SetProactiveDecisions(&fakeDecisionClient{answers: tc.answers}, &fakePersonaSource{}, 96*1024, "route-model")
			t.Cleanup(stop)

			p.deliver(t, proactiveGroupUpdate("probe message"))
			awaitParticipation(t, p)

			var records []map[string]any
			for _, line := range strings.Split(logs.String(), "\n") {
				var record map[string]any
				if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "proactive decision" {
					records = append(records, record)
				}
			}
			if len(records) != 1 {
				t.Fatalf("want exactly one decision record, got %d in:\n%s", len(records), logs.String())
			}
			record := records[0]

			want := map[string]any{
				"level":   tc.level,
				"action":  tc.action,
				"reason":  tc.reason,
				"profile": string(tc.profile),
				"model":   "decision-model",
			}
			for key, value := range want {
				if record[key] != value {
					t.Errorf("%s = %v, want %v", key, record[key], value)
				}
			}
			if _, ok := record["duration"].(string); !ok {
				t.Errorf("duration missing: %v", record)
			}
			for _, key := range []string{"base", "relevance", "intrusion", "contribution", "react_suitable", "reply_suitable"} {
				if _, ok := record[key].(float64); ok != tc.scored {
					t.Errorf("score %s present = %v, want %v", key, ok, tc.scored)
				}
			}
			for _, key := range []string{"chat_id", "message_id"} {
				if _, ok := record[key]; ok {
					t.Errorf("decision record must not carry %s", key)
				}
			}
		})
	}
}
