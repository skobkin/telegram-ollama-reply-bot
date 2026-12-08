package bot

import (
	"context"
	"slices"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/tooluse"
)

// The resolved chat config's URL fetch policy must reach the tool runtime for
// every turn: a chat with fetching off never sees fetch_url_content.
func TestConversationTurnPassesURLFetchPolicyToToolRuntime(t *testing.T) {
	for _, tc := range []struct {
		policy     adminconfig.URLFetchPolicy
		advertised bool
	}{
		{adminconfig.URLFetchOff, false},
		{adminconfig.URLFetchKnownOnly, true},
		{adminconfig.URLFetchUnrestricted, true},
	} {
		t.Run(string(tc.policy), func(t *testing.T) {
			p := newProactiveTestBot(t, nil)
			p.bot.tools = tooluse.New(p.llm, p.history, nil, nil, apiActionSender{api: p.apiBot}, nil, p.bot.logger, tooluse.Config{
				MaxIterations: 6,
				BotIdentity:   tooluse.BotIdentity{UserID: testBotID.ID, Name: testBotID.FirstName},
			})
			p.llm.responses = []llm.Response{{Message: llm.TextMessage(llm.RoleAssistant, "done")}}

			toolStatsTurn(context.Background(), t, p, llmcontext.TriggerMention, adminconfig.ResolvedChatConfig{URLFetchPolicy: tc.policy})

			p.llm.mu.Lock()
			advertised := slices.Clone(p.llm.lastTools)
			p.llm.mu.Unlock()

			if len(advertised) == 0 {
				t.Fatal("fixture must advertise at least one tool")
			}
			if got := slices.Contains(advertised, "fetch_url_content"); got != tc.advertised {
				t.Fatalf("fetch_url_content advertised = %v, want %v (tools: %v)", got, tc.advertised, advertised)
			}
		})
	}
}
