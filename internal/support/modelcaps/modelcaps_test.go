package modelcaps

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestModelFits(t *testing.T) {
	t.Parallel()

	const (
		chat     = "chat"
		vision   = "vision"
		decide   = "decisions"
		imageGen = "image"
	)

	all := []string{chat, vision, decide, imageGen}
	purposes := map[string]Purpose{chat: Chat, vision: Vision, decide: Decisions, imageGen: ImageGeneration}

	cases := []struct {
		name  string
		entry string
		fits  []string
	}{
		// Nothing advertised: every picker keeps the model.
		{"bare openai entry", `{"id":"m","object":"model","created":1,"owned_by":"openai"}`, all},
		{"unrecognised capability keys", `{"id":"m","capabilities":{"fine_tuning":true,"turbo":{"level":2}}}`, all},
		{"unrecognised shapes", `{"id":"m","architecture":"qwen","capabilities":"many","type":"model"}`, all},
		{"null fields", `{"id":"m","architecture":null,"capabilities":null}`, all},

		// llama-swap, as in issue #217.
		{
			"llama-swap embedding with text output",
			`{"id":"m","architecture":{"input_modalities":["text"],"modality":"text->text","output_modalities":["text"]},"capabilities":{"embeddings":true}}`,
			nil,
		},
		{
			"llama-swap embedding without output modalities",
			`{"id":"m","architecture":{"input_modalities":["text"]},"capabilities":{"embeddings":true}}`,
			nil,
		},
		{
			"llama-swap decision model",
			`{"id":"m","architecture":{"input_modalities":["text"],"modality":"text->decisions","output_modalities":["decisions"]},"capabilities":{"decisions":true}}`,
			[]string{decide},
		},
		{
			"llama-swap text model",
			`{"id":"m","architecture":{"input_modalities":["text"],"modality":"text->text","output_modalities":["text"]},"capabilities":{"function_calling":true},"supported_parameters":["tools"]}`,
			[]string{chat},
		},
		{
			"llama-swap vision model",
			`{"id":"m","architecture":{"input_modalities":["text","image"],"output_modalities":["text"]},"capabilities":{"vision":true}}`,
			[]string{chat, vision},
		},
		{
			"llama-swap tools only leaves image input open",
			`{"id":"m","capabilities":{"function_calling":true}}`,
			[]string{chat, vision},
		},
		{
			"llama-swap image generation",
			`{"id":"m","architecture":{"input_modalities":["text"],"output_modalities":["image"]},"capabilities":{"image_generation":true}}`,
			[]string{imageGen},
		},
		{
			"llama-swap transcription",
			`{"id":"m","architecture":{"input_modalities":["audio"],"output_modalities":["text"]},"capabilities":{"audio_transcriptions":true}}`,
			nil,
		},
		{
			"llama-swap speech",
			`{"id":"m","architecture":{"input_modalities":["text"],"output_modalities":["audio"]},"capabilities":{"audio_speech":true}}`,
			nil,
		},
		{"llama-swap reranker", `{"id":"m","capabilities":{"reranker":true}}`, nil},

		// llama.cpp: modalities only; a decision model may also generate text.
		{
			"llama.cpp text and decisions",
			`{"id":"m","architecture":{"input_modalities":["text"],"output_modalities":["text","decisions"]}}`,
			[]string{chat, decide},
		},
		// Input alone does not say what a model produces.
		{
			"input modalities only",
			`{"id":"m","architecture":{"input_modalities":["text","image"]}}`,
			all,
		},

		// OpenRouter.
		{
			"openrouter multimodal chat",
			`{"id":"m","architecture":{"input_modalities":["file","image","text"],"output_modalities":["text"]}}`,
			[]string{chat, vision},
		},
		{
			"openrouter image and text output",
			`{"id":"m","architecture":{"input_modalities":["text","image"],"output_modalities":["image","text"]}}`,
			[]string{chat, vision, imageGen},
		},
		{
			"openrouter embeddings output",
			`{"id":"m","architecture":{"input_modalities":["text"],"output_modalities":["embeddings"]}}`,
			nil,
		},
		{
			"modality string only",
			`{"id":"m","architecture":{"modality":"text+image->text"}}`,
			[]string{chat, vision},
		},

		// Mistral.
		{
			"mistral vision chat",
			`{"id":"m","capabilities":{"completion_chat":true,"function_calling":true,"vision":true}}`,
			[]string{chat, vision},
		},
		{
			"mistral text chat",
			`{"id":"m","capabilities":{"completion_chat":true,"vision":false}}`,
			[]string{chat},
		},
		{
			"mistral non-chat",
			`{"id":"m","capabilities":{"completion_chat":false,"function_calling":false,"vision":false,"classification":true}}`,
			nil,
		},

		// Capability arrays.
		{"array multimodal", `{"id":"m","capabilities":["completion","multimodal"]}`, []string{chat, vision}},
		{"array completion only", `{"id":"m","capabilities":["completion"]}`, []string{chat, vision}},
		{"array embedding", `{"id":"m","capabilities":["embedding"]}`, nil},

		// LM Studio's native listing.
		{"lm studio llm", `{"id":"m","type":"llm"}`, []string{chat}},
		{"lm studio vlm", `{"id":"m","type":"vlm"}`, []string{chat, vision}},
		{"lm studio embeddings", `{"id":"m","type":"embeddings"}`, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var model Model
			if err := json.Unmarshal([]byte(tc.entry), &model); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}

			if model.ID != "m" {
				t.Fatalf("id = %q, want m", model.ID)
			}

			for _, name := range all {
				want := slices.Contains(tc.fits, name)
				if got := model.Fits(purposes[name]); got != want {
					t.Errorf("Fits(%s) = %v, want %v", name, got, want)
				}
			}
		})
	}
}

func TestFilterKeepsOrderAndFittingIDs(t *testing.T) {
	t.Parallel()

	var models []Model

	payload := `[{"id":"z-chat"},{"id":"embed","capabilities":{"embeddings":true}},{"id":"a-chat"}]`
	if err := json.Unmarshal([]byte(payload), &models); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if got, want := Filter(models, Chat), []string{"z-chat", "a-chat"}; !slices.Equal(got, want) {
		t.Fatalf("Filter = %v, want %v", got, want)
	}

	if got := Filter(nil, Chat); len(got) != 0 {
		t.Fatalf("Filter(nil) = %v, want empty", got)
	}
}

func TestModelRejectsNonObjectEntries(t *testing.T) {
	t.Parallel()

	var model Model
	if err := json.Unmarshal([]byte(`"just-a-name"`), &model); err == nil {
		t.Fatal("a non-object entry must not decode")
	}
}
