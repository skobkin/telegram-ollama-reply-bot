// Package modelcaps reads what a model listing says about each model, so a
// picker can leave out the models that cannot do its job.
//
// No standard exists for this. The parser reads the shapes seen in the wild:
// "architecture" modalities (llama.cpp, llama-swap, OpenRouter), a
// "capabilities" object of flags (Mistral, llama-swap) or list of names, and
// LM Studio's "type". Plain OpenAI listings carry none of them. Anything not
// recognised counts as not advertised, and a model is only left out when the
// listing says it does not fit.
package modelcaps

import (
	"encoding/json"
	"slices"
	"strings"
)

// Purpose is the job a model is picked for.
type Purpose int

const (
	// Chat is text generation from text input.
	Chat Purpose = iota
	// Vision is Chat that also takes images.
	Vision
	// Decisions is System One decision evaluation.
	Decisions
	// ImageGeneration produces images.
	ImageGeneration
)

const (
	modalityText      = "text"
	modalityImage     = "image"
	modalityDecisions = "decisions"
)

// Model is one entry of a backend model listing.
type Model struct {
	ID string

	input  []string
	output []string

	chat         bool
	notChat      bool
	embeddings   bool
	reranker     bool
	decisions    bool
	imageOutput  bool
	imageInput   bool
	noImageInput bool
}

// UnmarshalJSON reads the ID and whatever capability metadata the entry has.
// Only an entry that is not an object, or whose ID is not a string, is an
// error: unexpected metadata is ignored, never fatal.
func (m *Model) UnmarshalJSON(data []byte) error {
	var entry struct {
		ID           string          `json:"id"`
		Type         json.RawMessage `json:"type"`
		Architecture json.RawMessage `json:"architecture"`
		Capabilities json.RawMessage `json:"capabilities"`
	}

	if err := json.Unmarshal(data, &entry); err != nil {
		return err
	}

	*m = Model{ID: entry.ID}
	m.readArchitecture(entry.Architecture)
	m.readCapabilities(entry.Capabilities)
	m.readType(entry.Type)

	return nil
}

// Fits reports whether the model may serve the purpose. It is false only when
// the listing says otherwise.
func (m Model) Fits(purpose Purpose) bool {
	switch purpose {
	case Chat:
		return m.fitsChat()
	case Vision:
		return m.fitsChat() && (m.imageInput || !m.noImageInput)
	case Decisions:
		return !m.roleAdvertised() || m.decisions
	case ImageGeneration:
		return !m.roleAdvertised() || m.imageOutput
	default:
		return true
	}
}

// Filter returns the IDs of the models that fit the purpose, in listing order.
func Filter(models []Model, purpose Purpose) []string {
	ids := make([]string, 0, len(models))

	for _, model := range models {
		if model.Fits(purpose) {
			ids = append(ids, model.ID)
		}
	}

	return ids
}

func (m Model) fitsChat() bool {
	switch {
	case m.chat:
		return true
	case m.notChat, m.embeddings, m.reranker:
		return false
	case len(m.input) > 0 && !slices.Contains(m.input, modalityText):
		return false
	case len(m.output) > 0:
		// A model may both generate text and answer decisions.
		return slices.Contains(m.output, modalityText)
	default:
		return !m.decisions && !m.imageOutput
	}
}

// roleAdvertised reports whether the listing says what the model produces.
// Input modalities alone do not.
func (m Model) roleAdvertised() bool {
	return len(m.output) > 0 || m.chat || m.notChat || m.embeddings || m.reranker || m.decisions || m.imageOutput
}

func (m *Model) readArchitecture(raw json.RawMessage) {
	var architecture struct {
		Input    json.RawMessage `json:"input_modalities"`
		Output   json.RawMessage `json:"output_modalities"`
		Modality json.RawMessage `json:"modality"`
	}

	if json.Unmarshal(raw, &architecture) != nil {
		return
	}

	m.input = stringList(architecture.Input)
	m.output = stringList(architecture.Output)

	// Older listings carry only the "text+image->text" summary.
	var modality string
	if json.Unmarshal(architecture.Modality, &modality) == nil {
		if in, out, found := strings.Cut(strings.ToLower(modality), "->"); found {
			if len(m.input) == 0 && in != "" {
				m.input = strings.Split(in, "+")
			}

			if len(m.output) == 0 && out != "" {
				m.output = strings.Split(out, "+")
			}
		}
	}

	if len(m.input) > 0 {
		if slices.Contains(m.input, modalityImage) {
			m.imageInput = true
		} else {
			m.noImageInput = true
		}
	}

	m.decisions = m.decisions || slices.Contains(m.output, modalityDecisions)
	m.imageOutput = m.imageOutput || slices.Contains(m.output, modalityImage)
}

func (m *Model) readCapabilities(raw json.RawMessage) {
	// A list names what a model does; leaving a name out denies nothing.
	if names := stringList(raw); names != nil {
		for _, name := range names {
			m.readCapability(name, true)
		}

		return
	}

	var flags map[string]json.RawMessage
	if json.Unmarshal(raw, &flags) != nil {
		return
	}

	for name, value := range flags {
		var enabled *bool
		if json.Unmarshal(value, &enabled) == nil && enabled != nil {
			m.readCapability(strings.ToLower(name), *enabled)
		}
	}
}

// readCapability applies one named flag. A false value means something only
// for the flags a backend is known to report either way.
func (m *Model) readCapability(name string, enabled bool) {
	switch name {
	case "completion_chat":
		m.chat = m.chat || enabled
		m.notChat = !enabled
	case "completion", "function_calling", "tool_use":
		m.chat = m.chat || enabled
	case "vision", "multimodal":
		if enabled {
			m.imageInput = true
		} else {
			m.noImageInput = true
		}
	case "embedding", "embeddings":
		m.embeddings = m.embeddings || enabled
	case "reranker", "rerank":
		m.reranker = m.reranker || enabled
	case modalityDecisions:
		m.decisions = m.decisions || enabled
	case "image_generation", "image_to_image":
		m.imageOutput = m.imageOutput || enabled
	}
}

func (m *Model) readType(raw json.RawMessage) {
	var kind string
	if json.Unmarshal(raw, &kind) != nil {
		return
	}

	switch strings.ToLower(kind) {
	case "llm":
		m.chat = true
		m.noImageInput = true
	case "vlm":
		m.chat = true
		m.imageInput = true
	case "embedding", "embeddings":
		m.embeddings = true
	}
}

// stringList returns the lowercased strings of a JSON array, or nil when raw
// is anything else.
func stringList(raw json.RawMessage) []string {
	var values []string
	if json.Unmarshal(raw, &values) != nil {
		return nil
	}

	for i := range values {
		values[i] = strings.ToLower(values[i])
	}

	return values
}
