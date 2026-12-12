package bot

import (
	"context"
	"slices"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/tooluse"
)

// The chat's scheduled tasks switch must reach the tool runtime on every turn,
// so a chat that disabled tasks never sees add_scheduled_task.
func TestConversationTurnPassesScheduledTasksSwitchToToolRuntime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{"enabled chat", true},
		{"disabled chat", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProactiveTestBot(t, nil)
			p.bot.tools = tooluse.New(p.llm, p.history, nil, nil, apiActionSender{api: p.apiBot}, &reminders.Service{}, p.bot.logger, tooluse.Config{
				BotIdentity: tooluse.BotIdentity{UserID: testBotID.ID, Name: testBotID.FirstName},
			})
			p.llm.responses = []llm.Response{{Message: llm.TextMessage(llm.RoleAssistant, "done")}}

			toolStatsTurn(context.Background(), t, p, llmcontext.TriggerMention, adminconfig.ResolvedChatConfig{ScheduledTasksEnabled: tc.enabled})

			p.llm.mu.Lock()
			advertised := slices.Clone(p.llm.lastTools)
			p.llm.mu.Unlock()

			if got := slices.Contains(advertised, "add_scheduled_task"); got != tc.enabled {
				t.Fatalf("add_scheduled_task advertised = %v, want %v (tools: %v)", got, tc.enabled, advertised)
			}
		})
	}
}
