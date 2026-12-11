package adminconfig

import "testing"

func TestPromptFeatureLabel(t *testing.T) {
	cases := map[PromptFeature]string{
		PromptFeatureChat:                    "Chat",
		PromptFeatureSummarize:               "Summarize",
		PromptFeatureImageRecognition:        "Image recognition",
		PromptFeatureDecisionInstructions:    "Decision instructions",
		PromptFeature("something_not_known"): "something_not_known",
	}

	for feature, want := range cases {
		if got := PromptFeatureLabel(feature); got != want {
			t.Errorf("PromptFeatureLabel(%q) = %q, want %q", feature, got, want)
		}
	}

	// The instructions are listed with the prompts but are not a template.
	if IsPromptFeature(PromptFeatureDecisionInstructions) {
		t.Error("decision instructions must not be a template prompt feature")
	}
}
