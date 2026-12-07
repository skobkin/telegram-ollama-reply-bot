package systemone

import (
	"context"
	"errors"
	"maps"
	"math"
	"net/http"
	"strconv"
	"testing"
)

// scoreEpsilon bounds the float comparison of computed ordinal means.
const scoreEpsilon = 1e-12

// evaluateBody runs one request through the real client against a backend
// that answers with body.
func evaluateBody(t *testing.T, questions map[string]Question, body string) (map[string]Answer, error) {
	t.Helper()

	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}), nil)

	return client.Evaluate(context.Background(), Request{Model: "d1-2b", State: "synthetic state", Questions: questions})
}

// scoreOnly is a single score question with n levels.
func scoreOnly(n int) map[string]Question {
	return map[string]Question{"rating": Score("Rate it.", oversizedLevels(n))}
}

// scoreEnvelope wraps one score answer object into a synthetic response.
func scoreEnvelope(answer string) string {
	return `{"model":"d1-2b","answers":{"rating":` + answer + `}}`
}

func TestScoreIsComputedFromTheDistribution(t *testing.T) {
	cases := []struct {
		name   string
		levels int
		answer string
		want   float64
	}{
		{
			name: "discrete median differs from the expected level", levels: 4,
			answer: `{"type":"score","score":3,"probabilities":{"0":0.1,"1":0.1,"2":0.2,"3":0.6}}`,
			want:   2.3,
		},
		{
			name: "discrete median differs from both mean and argmax", levels: 4,
			answer: `{"type":"score","score":1,"probabilities":{"0":0.4,"1":0.15,"2":0.1,"3":0.35}}`,
			want:   1.4,
		},
		{
			name: "fractional reported score differs from the expected level", levels: 4,
			answer: `{"type":"score","score":2.75,"probabilities":{"0":0.25,"1":0.25,"2":0.25,"3":0.25}}`,
			want:   1.5,
		},
		{
			name: "legacy expected-mean response", levels: 4,
			answer: `{"type":"score","score":2.0858,"probabilities":{"0":0.0023,"1":0.116,"2":0.6753,"3":0.2064}}`,
			want:   2.0858,
		},
		{
			name: "all mass on the lowest level with a zero score", levels: 4,
			answer: `{"type":"score","score":0,"probabilities":{"0":1,"1":0,"2":0,"3":0}}`,
			want:   0,
		},
		{
			name: "all mass on the highest level with an endpoint score", levels: 4,
			answer: `{"type":"score","score":3,"probabilities":{"0":0,"1":0,"2":0,"3":1}}`,
			want:   3,
		},
		{
			name: "two levels", levels: 2,
			answer: `{"type":"score","score":1,"probabilities":{"0":0.3,"1":0.7}}`,
			want:   0.7,
		},
		{
			name: "five levels", levels: 5,
			answer: `{"type":"score","score":2,"probabilities":{"0":0.1,"1":0.1,"2":0.4,"3":0.1,"4":0.3}}`,
			want:   2.4,
		},
		{
			name: "ten levels", levels: 10,
			answer: `{"type":"score","score":9,"probabilities":{"0":0.1,"1":0.1,"2":0.1,"3":0.1,"4":0.1,"5":0.1,"6":0.1,"7":0.1,"8":0.1,"9":0.1}}`,
			want:   4.5,
		},
		{
			// Uncorrected Σ(i·p_i) is 3.0018, above the highest level.
			name: "sum slightly above one stays inside the scale", levels: 4,
			answer: `{"type":"score","score":3,"probabilities":{"0":0,"1":0,"2":0.0009,"3":1.0}}`,
			want:   3.0018 / 1.0009,
		},
		{
			name: "sum slightly below one", levels: 4,
			answer: `{"type":"score","score":1,"probabilities":{"0":0,"1":0.4995,"2":0.4996,"3":0}}`,
			want:   (0.4995 + 2*0.4996) / 0.9991,
		},
		{
			name: "confidence zero", levels: 4,
			answer: `{"type":"score","score":2,"probabilities":{"0":0.1,"1":0.2,"2":0.3,"3":0.4},"confidence":0}`,
			want:   2.0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			answers, err := evaluateBody(t, scoreOnly(tc.levels), scoreEnvelope(tc.answer))
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}

			got := answers["rating"].Score
			if math.Abs(got-tc.want) > scoreEpsilon {
				t.Fatalf("score = %v, want %v", got, tc.want)
			}
			if got < 0 || got > float64(tc.levels-1) {
				t.Fatalf("score %v left the [0,%d] scale", got, tc.levels-1)
			}
		})
	}
}

// TestScoreIgnoresTheReportedReadout pins that backends reading the same
// distribution differently produce the same application score.
func TestScoreIgnoresTheReportedReadout(t *testing.T) {
	const probabilities = `"probabilities":{"0":0.1,"1":0.2,"2":0.3,"3":0.4}`

	for _, wire := range []string{"0", "1", "2", "2.0", "2.31", "3"} {
		answers, err := evaluateBody(t, scoreOnly(4), scoreEnvelope(`{"type":"score","score":`+wire+`,`+probabilities+`}`))
		if err != nil {
			t.Fatalf("wire score %s: %v", wire, err)
		}
		if got := answers["rating"].Score; math.Abs(got-2.0) > scoreEpsilon {
			t.Fatalf("wire score %s changed the application score to %v", wire, got)
		}
	}
}

// TestScoreAnswerStaysStrict pins that ignoring the reported readout relaxed
// nothing else: both the score field and the distribution are still validated.
func TestScoreAnswerStaysStrict(t *testing.T) {
	const probabilities = `"probabilities":{"0":0.1,"1":0.2,"2":0.3,"3":0.4}`

	cases := map[string]string{
		"missing":             `{"type":"score",` + probabilities + `}`,
		"null":                `{"type":"score","score":null,` + probabilities + `}`,
		"negative":            `{"type":"score","score":-0.001,` + probabilities + `}`,
		"above maximum":       `{"type":"score","score":3.001,` + probabilities + `}`,
		"string":              `{"type":"score","score":"2",` + probabilities + `}`,
		"boolean":             `{"type":"score","score":true,` + probabilities + `}`,
		"not finite":          `{"type":"score","score":1e400,` + probabilities + `}`,
		"sum above tolerance": `{"type":"score","score":2,"probabilities":{"0":0.1,"1":0.2,"2":0.3,"3":0.402}}`,
		"sum below tolerance": `{"type":"score","score":2,"probabilities":{"0":0.1,"1":0.2,"2":0.3,"3":0.398}}`,
	}

	for name, answer := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := evaluateBody(t, scoreOnly(4), scoreEnvelope(answer)); !errors.Is(err, ErrMalformed) {
				t.Fatalf("expected ErrMalformed, got %v", err)
			}
		})
	}
}

// --- LiquidAI D1 fixtures ---

// d1TwoBScoreAnswer is a single score answer extracted from an operator
// experiment with D1 2B (Q8_0). It is not a complete captured HTTP response:
// the tests wrap it in a synthetic envelope with a matching five-level
// request. The reported score is the median level.
const d1TwoBScoreAnswer = `{
  "type": "score",
  "score": 3.0,
  "probabilities": {
    "0": 0.02067359002755043,
    "1": 0.08342846983240793,
    "2": 0.29596668649629926,
    "3": 0.40518298942864467,
    "4": 0.19474826421509767
  },
  "confidence": 0.40518298942864467
}`

// d1OmniSyntheticResponse is synthetic, not captured: it imitates the shape
// of a D1 Omni 600M reply with a fractional score, a zero confidence, and a
// GGUF path in the model metadata.
const d1OmniSyntheticResponse = `{
  "model": "/synthetic/models/d1-omni-600m-Q8_0.gguf",
  "answers": {
    "rating": {"type":"score","score":1.37,"probabilities":{"0":0.3,"1":0.3,"2":0.2,"3":0.2},"confidence":0},
    "angry": {"type":"noul","noul":0.41,"confidence":0},
    "route": {"type":"choice","choice":"shipping","probabilities":{"billing":0.2,"shipping":0.7,"technical":0.1},"confidence":0}
  }
}`

func TestD1TwoBExtractedScoreAnswer(t *testing.T) {
	body := `{"model":"/synthetic/models/d1-2B-Q8_0.gguf","answers":{"rating":` + d1TwoBScoreAnswer + `}}`

	answers, err := evaluateBody(t, scoreOnly(5), body)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}

	answer := answers["rating"]
	if math.Abs(answer.Score-2.669903867971331) > scoreEpsilon {
		t.Fatalf("score = %v, want 2.669903867971331", answer.Score)
	}
	if normalized := answer.Score / 4; math.Abs(normalized-0.6674759669928327) > scoreEpsilon {
		t.Fatalf("normalized = %v, want 0.6674759669928327", normalized)
	}

	// The distribution stays exactly as validated: no renormalization.
	want := map[string]float64{
		"0": 0.02067359002755043,
		"1": 0.08342846983240793,
		"2": 0.29596668649629926,
		"3": 0.40518298942864467,
		"4": 0.19474826421509767,
	}
	if !maps.Equal(answer.Probabilities, want) {
		t.Fatalf("probabilities = %v, want %v", answer.Probabilities, want)
	}
}

func TestD1OmniSyntheticMixedBatch(t *testing.T) {
	questions := map[string]Question{
		"rating": Score("Rate it.", oversizedLevels(4)),
		"angry":  referenceQuestions()["angry"],
		"route":  referenceQuestions()["route"],
	}

	answers, err := evaluateBody(t, questions, d1OmniSyntheticResponse)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}

	if got := answers["rating"].Score; math.Abs(got-1.3) > scoreEpsilon {
		t.Fatalf("score = %v, want 1.3", got)
	}
	if answers["angry"].Noul != 0.41 {
		t.Fatalf("noul must pass through untransformed, got %v", answers["angry"].Noul)
	}
	if answers["route"].Choice != "shipping" {
		t.Fatalf("choice = %q, want shipping", answers["route"].Choice)
	}
}

// boundaryDistribution sums to 1.001 up to float rounding: some addition
// orders land inside distributionSumTolerance and others just outside it.
var boundaryDistribution = []float64{0.0182, 0.1262, 0.0082, 0.0519, 0.7965}

// TestProbabilitySumVerdictIsDeterministic uses a distribution on the sum
// tolerance boundary, where the order of float additions decides the verdict.
// The validator must always add in the same key order.
func TestProbabilitySumVerdictIsDeterministic(t *testing.T) {
	options := make(map[string]any, len(boundaryDistribution))
	for i := range boundaryDistribution {
		options["o"+strconv.Itoa(i)] = nil
	}
	question := Choice("Pick one.", options)

	wire := wireAnswer{Probabilities: map[string]*float64{}}
	for i, p := range boundaryDistribution {
		wire.Probabilities["o"+strconv.Itoa(i)] = &p
	}

	_, firstErr := wire.validatedDistribution(question.ChoiceOptions(), "choice options")
	for range 500 {
		_, err := wire.validatedDistribution(question.ChoiceOptions(), "choice options")
		if (err == nil) != (firstErr == nil) {
			t.Fatalf("verdict changed between calls: first %v, then %v", firstErr, err)
		}
	}
}

// TestWeightedLevelMeanIsDeterministic builds the same distribution with
// different map insertion orders and requires bit-identical means.
func TestWeightedLevelMeanIsDeterministic(t *testing.T) {
	values := []float64{0.1, 0.2, 0.3, 0.05, 0.07, 0.08, 0.11, 0.03, 0.02, 0.04}

	weighted, total := 0.0, 0.0
	for i, p := range values {
		weighted += float64(i) * p
		total += p
	}
	want := math.Float64bits(weighted / total)

	for shift := range 200 {
		probs := make(map[string]float64, len(values))
		for i := range values {
			level := (i*3 + shift) % len(values)
			probs[strconv.Itoa(level)] = values[level]
		}

		got, err := weightedLevelMean(probs, len(values))
		if err != nil {
			t.Fatalf("mean: %v", err)
		}
		if math.Float64bits(got) != want {
			t.Fatalf("shift %d: mean %v differs from the ascending-order result", shift, got)
		}
	}
}

// TestWeightedLevelMeanNeverConcealsBadInput pins that only float rounding is
// clamped: input that validation should have stopped is still an error.
func TestWeightedLevelMeanNeverConcealsBadInput(t *testing.T) {
	cases := map[string]map[string]float64{
		"above the scale": {"0": -0.5, "1": 1.5},
		"below the scale": {"0": 1.5, "1": -0.5},
		"zero total":      {"0": 0, "1": 0},
	}

	for name, probs := range cases {
		t.Run(name, func(t *testing.T) {
			if mean, err := weightedLevelMean(probs, 2); !errors.Is(err, ErrMalformed) {
				t.Fatalf("expected ErrMalformed, got mean %v, err %v", mean, err)
			}
		})
	}
}
