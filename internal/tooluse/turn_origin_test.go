package tooluse

import (
	"testing"

	"telegram-ollama-reply-bot/internal/llm"
)

func TestTurnOriginAttributesRequestsToTheTurnMode(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                 string
		proactive, scheduled bool
		want                 llm.Origin
	}{
		{"explicit", false, false, llm.OriginExplicit},
		{"proactive", true, false, llm.OriginProactive},
		{"scheduled", false, true, llm.OriginScheduled},
	} {
		if got := turnOrigin(tc.proactive, tc.scheduled); got != tc.want {
			t.Errorf("%s: origin = %q, want %q", tc.name, got, tc.want)
		}
	}
}
