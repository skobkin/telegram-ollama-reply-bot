package tooluse

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/systemone"
)

// deadlineDecisionClient records the deadline each decision request runs
// under.
type deadlineDecisionClient struct {
	remaining []time.Duration
}

func (c *deadlineDecisionClient) Evaluate(ctx context.Context, _ systemone.Request) (map[string]systemone.Answer, error) {
	left := time.Duration(-1)
	if deadline, ok := ctx.Deadline(); ok {
		left = time.Until(deadline)
	}
	c.remaining = append(c.remaining, left)

	return map[string]systemone.Answer{decisionChooseQuestionID: {Type: systemone.TypeChoice, Choice: "a"}}, nil
}

// One decision tool call runs under the decision timeout of the run's
// settings snapshot.
func TestDecisionToolCallUsesTheSnapshotTimeout(t *testing.T) {
	client := &deadlineDecisionClient{}
	runtime := New(&stubLLM{}, memoryConversations(t), &stubExtractor{}, nil, &stubActionSender{}, nil, testLogger(), Config{BotIdentity: testBotIdentity})
	runtime.AttachDecisionTools(client)

	settings := adminconfig.DefaultRuntimeSettings()
	settings.DecisionTimeout = 2 * time.Minute
	call := CallContext{run: &runState{systemOneModel: "m", runtime: settings}}
	if _, err := runtime.decisionChoose(context.Background(), call, json.RawMessage(`{"state":"s","question":"q","options":{"a":"A","b":"B"}}`)); err != nil {
		t.Fatalf("decision_choose: %v", err)
	}

	if len(client.remaining) != 1 || client.remaining[0] < 110*time.Second || client.remaining[0] > 2*time.Minute {
		t.Fatalf("the call must run under the 2m snapshot timeout: %v", client.remaining)
	}
}
