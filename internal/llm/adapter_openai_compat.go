package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/support/modelcaps"

	"github.com/sashabaranov/go-openai"
)

// maxModelListBytes bounds a model list body. Large aggregators serve
// hundreds of models with long descriptions, still well under this.
const maxModelListBytes = 16 << 20

type openAICompatBackend struct {
	client *openai.Client
	logger *slog.Logger

	// Model listing is requested directly: the SDK's model type drops the
	// capability metadata.
	baseURL string
	token   string
	doer    openai.HTTPDoer
}

// newOpenAICompatBackend builds the OpenAI-compatible backend. httpClient,
// when non-nil, is injected as the SDK's HTTP client (contract: nil keeps
// the SDK default, a bare http.Client on http.DefaultTransport). The app
// passes a secret-scrubbing doer so transport errors can never carry the
// API token into logs or Sentry events.
func newOpenAICompatBackend(cfg config.OpenAICompatBackendConfig, httpClient openai.HTTPDoer, logger *slog.Logger) backend {
	clientCfg := openai.DefaultConfig(cfg.APIToken)
	clientCfg.BaseURL = cfg.BaseURL

	if httpClient != nil {
		clientCfg.HTTPClient = httpClient
	}

	return &openAICompatBackend{
		client:  openai.NewClientWithConfig(clientCfg),
		logger:  logger,
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		token:   cfg.APIToken,
		doer:    clientCfg.HTTPClient,
	}
}

func (b *openAICompatBackend) Name() string {
	return config.LLMBackendOpenAICompat
}

func (b *openAICompatBackend) Capabilities() Capabilities {
	return Capabilities{
		ToolCalls:    true,
		ImageInput:   true,
		ModelListing: true,
	}
}

func (b *openAICompatBackend) Generate(ctx context.Context, req Request) (Response, error) {
	chatReq := openai.ChatCompletionRequest{
		Model: req.Model,
	}

	for _, message := range req.Messages {
		chatReq.Messages = append(chatReq.Messages, openAIMessageFromMessage(message))
	}

	if len(req.Tools) > 0 {
		chatReq.Tools = make([]openai.Tool, 0, len(req.Tools))
		for _, tool := range req.Tools {
			chatReq.Tools = append(chatReq.Tools, openai.Tool{
				Type: openai.ToolTypeFunction,
				Function: &openai.FunctionDefinition{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  tool.Parameters,
				},
			})
		}
	}

	resp, err := b.client.CreateChatCompletion(ctx, chatReq)
	if err != nil {
		return Response{}, err
	}

	if len(resp.Choices) < 1 {
		return Response{}, ErrNoChoices
	}

	choice := resp.Choices[0]

	usage := TokenUsage{
		PromptTokens:     resp.Usage.PromptTokens,
		CompletionTokens: resp.Usage.CompletionTokens,
		TotalTokens:      resp.Usage.TotalTokens,
	}
	// No details at all means "unknown", not 0. A details object that lacks
	// cached_tokens (audio or image counts only) cannot be told apart from a
	// reported 0: the library decodes the field into a plain int.
	if details := resp.Usage.PromptTokensDetails; details != nil {
		usage.CachedPromptTokens = details.CachedTokens
		usage.HasCachedPromptTokens = true
	}

	return Response{
		Backend:      b.Name(),
		Model:        resp.Model,
		FinishReason: finishReasonFromOpenAI(string(choice.FinishReason)),
		Message:      messageFromOpenAIMessage(choice.Message),
		Usage:        usage,
	}, nil
}

// ListModels reads GET {base}/models. Errors carry the status only, never the
// provider body.
func (b *openAICompatBackend) ListModels(ctx context.Context) ([]modelcaps.Model, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.baseURL+"/models", nil)
	if err != nil {
		return nil, fmt.Errorf("build model list request: %w", err)
	}

	req.Header.Set("Accept", "application/json")
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}

	resp, err := b.doer.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusBadRequest {
		return nil, fmt.Errorf("model list request failed with http status %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxModelListBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read model list: %w", err)
	}

	if len(raw) > maxModelListBytes {
		return nil, fmt.Errorf("model list exceeds %d bytes", maxModelListBytes)
	}

	var body struct {
		Data []modelcaps.Model `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("decode model list: %w", err)
	}

	return body.Data, nil
}

func openAIMessageFromMessage(message Message) openai.ChatCompletionMessage {
	result := openai.ChatCompletionMessage{
		Role:       string(message.Role),
		Name:       message.Name,
		ToolCallID: message.ToolCallID,
	}

	hasImage := false
	for _, part := range message.Parts {
		if part.Type == PartTypeImage {
			hasImage = true

			break
		}
	}

	if hasImage {
		for _, part := range message.Parts {
			switch part.Type {
			case PartTypeText:
				result.MultiContent = append(result.MultiContent, openai.ChatMessagePart{
					Type: openai.ChatMessagePartTypeText,
					Text: part.Text,
				})
			case PartTypeImage:
				mimeType := part.MIMEType
				if mimeType == "" {
					mimeType = "image/jpeg"
				}

				result.MultiContent = append(result.MultiContent, openai.ChatMessagePart{
					Type: openai.ChatMessagePartTypeImageURL,
					ImageURL: &openai.ChatMessageImageURL{
						URL: fmt.Sprintf("data:%s;base64,%s", mimeType, base64.StdEncoding.EncodeToString(part.ImageData)),
					},
				})
			}
		}
	} else {
		result.Content = message.Text()
	}

	if len(message.ToolCalls) > 0 {
		result.ToolCalls = make([]openai.ToolCall, 0, len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			result.ToolCalls = append(result.ToolCalls, openai.ToolCall{
				ID:   call.ID,
				Type: openai.ToolTypeFunction,
				Function: openai.FunctionCall{
					Name:      call.Name,
					Arguments: string(call.Arguments),
				},
			})
		}
	}

	return result
}

func messageFromOpenAIMessage(message openai.ChatCompletionMessage) Message {
	result := Message{
		Role:       Role(message.Role),
		Name:       message.Name,
		ToolCallID: message.ToolCallID,
	}

	if message.Content != "" {
		result.Parts = append(result.Parts, Part{Type: PartTypeText, Text: message.Content})
	}

	for _, part := range message.MultiContent {
		if part.Type == openai.ChatMessagePartTypeText {
			result.Parts = append(result.Parts, Part{Type: PartTypeText, Text: part.Text})
		}
	}

	if len(message.ToolCalls) > 0 {
		result.ToolCalls = make([]ToolCall, 0, len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			result.ToolCalls = append(result.ToolCalls, ToolCall{
				ID:        call.ID,
				Name:      call.Function.Name,
				Arguments: json.RawMessage(call.Function.Arguments),
			})
		}
	}

	return result
}

func finishReasonFromOpenAI(reason string) FinishReason {
	if reason == "tool_calls" {
		return FinishReasonToolCalls
	}

	return FinishReasonStop
}
