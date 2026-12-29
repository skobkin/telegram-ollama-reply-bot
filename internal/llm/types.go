package llm

import (
	"context"
	"encoding/json"
	"errors"

	"telegram-ollama-reply-bot/internal/support/modelcaps"
)

var (
	ErrLlmBackendRequestFailed = errors.New("llm back-end request failed")
	ErrNoChoices               = errors.New("no choices in LLM response")
	ErrTemplateProcessing      = errors.New("template processing failed")
	ErrUnknownBackend          = errors.New("unknown llm backend")
	ErrUnsupportedCapability   = errors.New("llm backend does not support requested capability")
	ErrBackendNotConfigured    = errors.New("llm backend is not configured")
	// ErrModelNotConfigured reports a request for a feature with no model
	// selected in the settings. It is an expected state of a fresh
	// deployment, not a defect: callers reply or skip without reporting it.
	ErrModelNotConfigured = errors.New("no model is selected for this feature")
)

type Feature string

const (
	FeatureChat             Feature = "chat"
	FeatureSummarize        Feature = "summarize"
	FeatureImageRecognition Feature = "image_recognition"
)

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type PartType string

const (
	PartTypeText  PartType = "text"
	PartTypeImage PartType = "image"
)

type FinishReason string

const (
	FinishReasonStop      FinishReason = "stop"
	FinishReasonToolCalls FinishReason = "tool_calls"
)

type Part struct {
	Type      PartType
	Text      string
	MIMEType  string
	ImageData []byte
}

type Message struct {
	Role       Role
	Name       string
	ToolCallID string
	Parts      []Part
	ToolCalls  []ToolCall
}

func TextMessage(role Role, text string) Message {
	return Message{
		Role: role,
		Parts: []Part{
			{Type: PartTypeText, Text: text},
		},
	}
}

func (m Message) Text() string {
	result := ""

	for _, part := range m.Parts {
		if part.Type == PartTypeText {
			result += part.Text
		}
	}

	return result
}

type ToolDefinition struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage
}

type Request struct {
	Feature  Feature
	Model    string
	Messages []Message
	Tools    []ToolDefinition
	// SilentErrors switches this request's failure diagnostics to
	// content-free form: backend errors are sanitized before logging,
	// Sentry capture, and return (the same treatment image recognition
	// always gets). Unsolicited proactive turns set it — their provider
	// error text can echo chat content, and nothing user-initiated is
	// waiting on the details. Ordinary requests keep the raw diagnostics.
	SilentErrors bool
	// Iteration is the request's position in the chat tool loop (0 = the
	// first request of a turn). Origin says what triggered the request.
	// Both only feed the request metrics; the zero values are the first
	// request and OriginNone.
	Iteration int
	Origin    Origin
}

type Response struct {
	Backend      string
	Model        string
	FinishReason FinishReason
	Message      Message
	Usage        TokenUsage
}

type TokenUsage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	Cost             float64
	// CachedPromptTokens is how many of the PromptTokens the backend took
	// from its prompt cache. It is meaningful only with
	// HasCachedPromptTokens: a backend that does not report the count is not
	// the same as one that reports 0.
	CachedPromptTokens    int
	HasCachedPromptTokens bool
}

type Capabilities struct {
	ToolCalls    bool
	ImageInput   bool
	ModelListing bool
}

type backend interface {
	Name() string
	Capabilities() Capabilities
	Generate(ctx context.Context, req Request) (Response, error)
	ListModels(ctx context.Context) ([]modelcaps.Model, error)
}
