package interactivity

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/systemone"
)

// d1Batch describes one synthetic D1-style rubric response. The fixtures
// imitate the protocol shape only; none is a captured reply.
type d1Batch struct {
	relevance     [4]float64
	wireScore     float64
	confidence    *float64
	intrusion     float64
	contribution  float64
	reactSuitable float64
	replySuitable float64
}

// mean is the expected relevance level of the batch distribution.
func (b d1Batch) mean() float64 {
	weighted, total := 0.0, 0.0
	for i, p := range b.relevance {
		weighted += float64(i) * p
		total += p
	}

	return weighted / total
}

// body renders the response, with a GGUF path as the model metadata.
func (b d1Batch) body(t *testing.T) []byte {
	t.Helper()

	probabilities := map[string]float64{}
	for i, p := range b.relevance {
		probabilities[strconv.Itoa(i)] = p
	}
	answers := map[string]map[string]any{
		QuestionRelevance:     {"type": "score", "score": b.wireScore, "probabilities": probabilities},
		QuestionIntrusion:     {"type": "noul", "noul": b.intrusion},
		QuestionContribution:  {"type": "noul", "noul": b.contribution},
		QuestionReactSuitable: {"type": "noul", "noul": b.reactSuitable},
		QuestionReplySuitable: {"type": "noul", "noul": b.replySuitable},
	}
	if b.confidence != nil {
		for _, answer := range answers {
			answer["confidence"] = *b.confidence
		}
	}

	body, err := json.Marshal(map[string]any{"model": "/synthetic/models/d1-2B-Q8_0.gguf", "answers": answers})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}

	return body
}

// replyBatch is a clearly engaging message. Its median relevance level (3)
// differs from the expected level (2.73) by far more than serialization
// rounding.
func replyBatch() d1Batch {
	return d1Batch{
		relevance:     [4]float64{0.02, 0.03, 0.15, 0.80},
		wireScore:     3,
		intrusion:     0.02,
		contribution:  0.98,
		reactSuitable: 0.9,
		replySuitable: 0.9,
	}
}

// decideThroughClient runs one decision with the production System One client
// against a backend that answers with body.
func decideThroughClient(t *testing.T, body []byte) (ActionDecision, error) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model     string `json:"model"`
			Questions map[string]struct {
				Type     string   `json:"type"`
				Criteria []string `json:"criteria"`
			} `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if request.Model != "d1-2b" {
			t.Errorf("request model = %q, want the resolved routing id", request.Model)
		}
		if len(request.Questions) != 5 {
			t.Errorf("expected five questions, got %d", len(request.Questions))
		}
		if q := request.Questions[QuestionRelevance]; q.Type != systemone.TypeScore || len(q.Criteria) != 4 {
			t.Errorf("relevance must be a four-level score question, got %+v", q)
		}
		for _, id := range []string{QuestionIntrusion, QuestionContribution, QuestionReactSuitable, QuestionReplySuitable} {
			if q := request.Questions[id]; q.Type != systemone.TypeNoul {
				t.Errorf("%s must be a noul question, got %q", id, q.Type)
			}
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)

	client, err := systemone.New(systemone.Config{
		BaseURL:          server.URL,
		Timeout:          5 * time.Second,
		MaxResponseBytes: 1 << 20,
		InputBudgetBytes: 96 << 10,
	}, discardLogger())
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	deps, _, resolver, _, _ := testEngineDeps(t)
	deps.Client = client
	resolver.decision = "d1-2b"
	engine, err := NewEngine(deps, discardLogger())
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}

	return engine.Decide(context.Background(), testInput())
}

// TestEngineDecidesFromD1Answers covers every action outcome of the existing
// policy (testInput uses the Talk (low) profile) with D1-style responses.
func TestEngineDecidesFromD1Answers(t *testing.T) {
	react := replyBatch()
	react.replySuitable = 0.1

	// Median level 1, expected level 0.7: base stays under both thresholds.
	quiet := replyBatch()
	quiet.relevance, quiet.wireScore, quiet.contribution = [4]float64{0.45, 0.45, 0.05, 0.05}, 1, 0.2

	veto := replyBatch()
	veto.intrusion = 0.95

	cases := []struct {
		name   string
		batch  d1Batch
		action InteractionAction
		reason DecisionReason
	}{
		{"reply", replyBatch(), ActionReply, ReasonReply},
		{"react", react, ActionReact, ReasonReact},
		{"below thresholds", quiet, ActionIgnore, ReasonBelowThresholds},
		{"intrusion veto", veto, ActionIgnore, ReasonIntrusionVeto},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision, err := decideThroughClient(t, tc.batch.body(t))
			if err != nil {
				t.Fatalf("decide: %v", err)
			}
			if decision.Action != tc.action || decision.Reason != tc.reason {
				t.Fatalf("got %s/%s, want %s/%s (scores %+v)",
					decision.Action, decision.Reason, tc.action, tc.reason, decision.Scores)
			}

			// Relevance is normalized exactly once; nouls map directly.
			if want := tc.batch.mean() / 3; math.Abs(decision.Scores.Relevance-want) > 1e-12 {
				t.Fatalf("relevance = %v, want %v", decision.Scores.Relevance, want)
			}
			got := decision.Scores
			if got.Intrusion != tc.batch.intrusion || got.Contribution != tc.batch.contribution ||
				got.ReactSuitable != tc.batch.reactSuitable || got.ReplySuitable != tc.batch.replySuitable {
				t.Fatalf("noul scores must map directly, got %+v", got)
			}
		})
	}
}

// TestEngineIgnoresReadoutAndConfidence pins that neither the reported score
// nor confidence changes a decision or its scores.
func TestEngineIgnoresReadoutAndConfidence(t *testing.T) {
	baseline, err := decideThroughClient(t, replyBatch().body(t))
	if err != nil {
		t.Fatalf("decide: %v", err)
	}

	variants := map[string]d1Batch{}
	for _, wire := range []float64{0, 1, 2, replyBatch().mean(), 3} {
		batch := replyBatch()
		batch.wireScore = wire
		variants["wire score "+strconv.FormatFloat(wire, 'f', 2, 64)] = batch
	}
	for _, confidence := range []float64{0, 0.5, 1} {
		batch := replyBatch()
		batch.confidence = &confidence
		variants["confidence "+strconv.FormatFloat(confidence, 'f', 2, 64)] = batch
	}

	for name, batch := range variants {
		t.Run(name, func(t *testing.T) {
			decision, err := decideThroughClient(t, batch.body(t))
			if err != nil {
				t.Fatalf("decide: %v", err)
			}
			if decision != baseline {
				t.Fatalf("decision changed: %+v, baseline %+v", decision, baseline)
			}
		})
	}
}

func TestEngineIgnoresMalformedD1Answer(t *testing.T) {
	outOfScale := replyBatch()
	outOfScale.wireScore = 3.5

	badSum := replyBatch()
	badSum.relevance = [4]float64{0.02, 0.03, 0.15, 0.70}

	badNoul := replyBatch()
	badNoul.contribution = 1.2

	for name, batch := range map[string]d1Batch{
		"reported score off the scale": outOfScale,
		"distribution sum":             badSum,
		"noul out of range":            badNoul,
	} {
		t.Run(name, func(t *testing.T) {
			decision, err := decideThroughClient(t, batch.body(t))
			if !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("expected ErrInvalidResponse, got %v", err)
			}
			if decision.Action != ActionIgnore || decision.Reason != ReasonEvidenceInvalid {
				t.Fatalf("got %s/%s, want ignore/evidence invalid", decision.Action, decision.Reason)
			}
		})
	}
}
