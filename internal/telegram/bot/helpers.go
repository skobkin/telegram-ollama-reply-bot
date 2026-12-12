package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/support/safeerr"
	"telegram-ollama-reply-bot/internal/telegram/transport"
	"telegram-ollama-reply-bot/internal/vision"
	"time"

	t "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
	tu "github.com/mymmrac/telego/telegoutil"
)

var (
	allowedURLSchemes = []string{"http", "https"}

	ErrImageRecognition = errors.New("image recognition error")
	ErrRequestTimeout   = errors.New("request timed out")
)

func (b *Bot) reply(originalMessage t.Message, newMessage *t.SendMessageParams) *t.SendMessageParams {
	return newMessage.WithReplyParameters(&t.ReplyParameters{
		MessageID: originalMessage.MessageID,
	})
}

// handlerContext returns a context tied to the current telego handler, falling back
// to the bot root context if the handler does not expose one.
func (b *Bot) handlerContext(handlerCtx *th.Context) context.Context {
	if handlerCtx != nil {
		if ctx := handlerCtx.Context(); ctx != nil {
			return ctx
		}
	}

	return b.ctx
}

func (b *Bot) loggerFromContext(ctx context.Context) *slog.Logger {
	return logging.FromContext(ctx, b.logger)
}

// ctxDeadlineReached reports whether the context's budget is spent: the
// deadline has passed, or the context is otherwise done. The deadline is
// compared against the clock, not ctx.Err alone: the transport enforces the
// deadline as a value (telego hands fasthttp the absolute deadline), so its
// timeout identity can surface a beat before the context timer marks the
// context done, and decisions keyed on Err alone race under load.
func ctxDeadlineReached(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	deadline, ok := ctx.Deadline()

	return ok && !time.Now().Before(deadline)
}

func (b *Bot) handlerLogger(ctx *th.Context) *slog.Logger {
	return b.loggerFromContext(b.handlerContext(ctx))
}

func (b *Bot) sendTyping(ctx context.Context, chatID t.ChatID) {
	logger := b.loggerFromContext(ctx)
	logger.Debug("setting typing chat action", "chat_id", chatID)

	err := b.api.SendChatAction(ctx, tu.ChatAction(chatID, "typing"))
	if err != nil {
		b.reportError(logger, "cannot set chat action", err, "chat_id", chatID)
	}
}

func (b *Bot) sendTypingUntil(ctx context.Context, chatID t.ChatID) {
	b.sendTyping(ctx, chatID)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.sendTyping(ctx, chatID)
		}
	}
}

// runWithTimeout wraps handler work with typing feedback and the processing
// deadline of the operation's settings snapshot.
func (b *Bot) runWithTimeout(baseCtx context.Context, chatID t.ChatID, timeout time.Duration, work func(ctx context.Context) error) error {
	return b.runWithPreviewTimeout(baseCtx, chatID, nil, timeout, work, nil)
}

// runWithPreviewTimeout wraps handler work with the processing deadline and
// — unless an active live preview already signals activity in the chat —
// the typing indicator. A run without a preview (mode off, master switch
// off, or no dispatcher wired) behaves exactly like runWithTimeout.
func (b *Bot) runWithPreviewTimeout(baseCtx context.Context, chatID t.ChatID, run *previewRun, timeout time.Duration, work func(ctx context.Context) error, acceptedCompletion func() bool) error {
	ctx, cancel := b.withProcessingDeadline(baseCtx, timeout)
	defer cancel()

	if run == nil {
		go b.sendTypingUntil(ctx, chatID)
	}

	return b.withinProcessingDeadline(ctx, work, acceptedCompletion)
}

// withinProcessingDeadline runs deadline-carrying work and maps deadline
// exceedance to ErrRequestTimeout with timeout statistics.
func (b *Bot) withinProcessingDeadline(ctx context.Context, work func(ctx context.Context) error, acceptedCompletion func() bool) error {
	err := work(ctx)
	// An accepted terminal tool is already a successful outcome. Do not
	// replace it with a late timeout notice or count a timeout afterwards.
	if err == nil && acceptedCompletion != nil && acceptedCompletion() {
		return nil
	}

	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			b.stats.LlmTimeout()

			return errors.Join(ErrRequestTimeout, err)
		}
		if ctxErr := ctx.Err(); errors.Is(ctxErr, context.DeadlineExceeded) {
			b.stats.LlmTimeout()

			return errors.Join(ErrRequestTimeout, err)
		}

		return err
	}

	if ctxErr := ctx.Err(); errors.Is(ctxErr, context.DeadlineExceeded) {
		b.stats.LlmTimeout()

		return ErrRequestTimeout
	}

	return nil
}

// withProcessingDeadline derives a child context that is cancelled either
// after timeout or when the parent is cancelled. The timeout comes from the
// operation's settings snapshot, so a settings change never shortens or
// extends an operation already running; a non-positive timeout means no
// deadline.
//
// REBASE(#231): one snapshot timeout covers the whole explicit turn. A
// proactive operation uses it for each of its own budgets instead: the
// image recognition before the decision and the action turn each get a
// deadline of this length (the decision has its own timeout, and the
// preflight a fixed one). Keep passing the snapshot value through. Remove
// this note after the rebase.
func (b *Bot) withProcessingDeadline(baseCtx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if baseCtx == nil {
		baseCtx = b.ctx
	}

	if timeout > 0 {
		return context.WithTimeout(baseCtx, timeout)
	}

	return context.WithCancel(baseCtx)
}

// imageRecognitionOf returns the image recognition setting of a resolved
// chat config: its effective switch and the snapshot's recognizer.
func imageRecognitionOf(resolved adminconfig.ResolvedChatConfig) llmcontext.ImageRecognition {
	return llmcontext.ImageRecognition{
		Enabled:    resolved.ImageRecognitionEnabled,
		Recognizer: resolved.Runtime.ImageRecognizer,
	}
}

func (b *Bot) hydrateMessagesWithImageDescriptions(ctx context.Context, messages []state.Message, images llmcontext.ImageRecognition) []state.Message {
	result := make([]state.Message, 0, len(messages))
	for i := range messages {
		msg := messages[i]
		b.ensureMessageImageDescription(ctx, &msg, images)
		result = append(result, msg)
	}

	return result
}

// decisionImageRecognitionOf is the image setting of the proactive decision
// context. While the operation's "Describe images before deciding" switch is
// off, the decision only reads descriptions the cache already holds: the
// recognizer runs after the decision, in the reaction or reply turn, for the
// images that turn answers.
//
// REBASE(#231): this cache-only variant belongs to the decision history
// read and the target hydration. Keep it on both when history reads gain a
// context and typed errors. Remove this note after the rebase.
func decisionImageRecognitionOf(resolved adminconfig.ResolvedChatConfig) llmcontext.ImageRecognition {
	images := imageRecognitionOf(resolved)
	images.CachedOnly = !resolved.DescribeImagesBeforeDeciding

	return images
}

// ensureMessageImageDescription describes a message's image, and those of
// its reply chain, with the operation's image setting: off renders a
// placeholder without any download, and a cached-only setting fills the
// description from the cache alone, leaving an uncached image undescribed
// (never a placeholder) so that a later call that may recognize still does.
func (b *Bot) ensureMessageImageDescription(ctx context.Context, msg *state.Message, images llmcontext.ImageRecognition) {
	if msg == nil {
		return
	}

	if msg.HasImage && msg.ImageMeta != nil && msg.Image == "" {
		if images.Enabled {
			if desc, ok := b.imageCache.Get(msg.ImageMeta); ok {
				msg.Image = desc
			} else if !images.CachedOnly {
				description, err := b.describeImage(ctx, msg.ImageMeta, images.Recognizer)
				switch {
				case errors.Is(err, llm.ErrModelNotConfigured):
					// No model selected: an operator state, not a defect.
					b.loggerFromContext(ctx).Debug("image not described: no model is selected", "file_id", msg.ImageMeta.FileID)
				case err != nil:
					b.reportError(b.loggerFromContext(ctx), "failed to describe image", err, "file_id", msg.ImageMeta.FileID)
				default:
					b.imageCache.Set(msg.ImageMeta, description)
					msg.Image = description
					b.loggerFromContext(ctx).Debug("image described", "file_id", msg.ImageMeta.FileID, "description_length", len(description))
				}
			}
		} else {
			msg.Image = "🖼️ Image attached (recognition disabled)"
		}
	}

	if msg.ReplyTo != nil {
		b.ensureMessageImageDescription(ctx, msg.ReplyTo, images)
	}
}

// noChatModelText answers an explicit request while no model is selected:
// a fresh deployment's expected state until an admin picks one, so it is
// told to the user instead of reported as an error.
const noChatModelText = "No chat model is selected yet. An admin can pick one in the admin menu (🤖 Models)."

func (b *Bot) trySendReplyError(ctx context.Context, message t.Message) {
	if ctx == nil {
		ctx = b.ctx
	}
	_, _ = b.sendMessage(ctx, b.reply(message, tu.Message(
		tu.ID(message.Chat.ID),
		"Error occurred while trying to send reply.",
	)))
}

func (b *Bot) isMentionOfMe(message t.Message) bool {
	textToCheck := message.Text
	entities := message.Entities
	if textToCheck == "" && message.Caption != "" {
		textToCheck = message.Caption
		entities = message.CaptionEntities
	}
	if textToCheck == "" {
		return false
	}

	for _, e := range entities {
		switch e.Type {
		case t.EntityTypeTextMention:
			if e.User != nil && e.User.ID == b.me.ID {
				return true
			}
		case t.EntityTypeMention:
			// Telegram usernames are case-insensitive.
			if strings.EqualFold(entityText(textToCheck, e), "@"+b.me.Username) {
				return true
			}
		}
	}

	return false
}

func entityText(text string, entity t.MessageEntity) string {
	r := []rune(text)
	start := utf16Index(r, entity.Offset)
	end := utf16Index(r, entity.Offset+entity.Length)
	if start < 0 || end > len(r) || start > end {
		return ""
	}

	return string(r[start:end])
}

func utf16Index(runes []rune, utf16Pos int) int {
	count := 0
	for i, r := range runes {
		if r > 0xFFFF {
			count += 2
		} else {
			count++
		}
		if count > utf16Pos {
			return i
		}
	}

	return len(runes)
}

func (b *Bot) isReplyToMe(message t.Message) bool {
	if message.ReplyToMessage == nil {
		return false
	}
	if message.ReplyToMessage.From == nil {
		return false
	}

	replyToMessage := message.ReplyToMessage

	return replyToMessage != nil && replyToMessage.From.ID == b.me.ID
}

func (b *Bot) isPrivateWithMe(message t.Message) bool {
	return message.Chat.Type == t.ChatTypePrivate
}

func isValidAndAllowedURL(text string) bool {
	u, err := url.Parse(text)
	if err != nil {
		// A malformed argument is user input, not a defect: the parse error
		// quotes the whole text, so it is neither captured nor logged.
		return false
	}

	if !slices.Contains(allowedURLSchemes, strings.ToLower(u.Scheme)) {
		return false
	}

	return true
}

func (b *Bot) isFromAdmin(message *t.Message) bool {
	if message == nil || message.From == nil {
		return false
	}

	return slices.Contains(b.cfg.AdminIDs, message.From.ID)
}

func (b *Bot) isAdminDM(message *t.Message) bool {
	return message != nil && message.Chat.Type == t.ChatTypePrivate && b.isFromAdmin(message)
}

func chatDisplayName(chat t.Chat) string {
	switch {
	case chat.Title != "":
		return chat.Title
	case chat.Username != "":
		return chat.Username
	case chat.FirstName != "" || chat.LastName != "":
		return strings.TrimSpace(chat.FirstName + " " + chat.LastName)
	default:
		return ""
	}
}

// fetchImageFile performs the shared Telegram image retrieval pipeline: the
// reported-size pre-check against the configured bound (before any bytes are
// transferred), the sanitized getFile metadata request, and the bounded,
// sanitized file download. The Telegram file URL embeds the bot token, so no
// raw transport cause ever reaches the returned error chain.
func (b *Bot) fetchImageFile(ctx context.Context, imageMeta *state.ImageMeta) ([]byte, error) {
	maxBytes := b.imageRecognition.MaxImageBytes
	if maxBytes > 0 && int64(imageMeta.FileSize) > maxBytes {
		b.loggerFromContext(ctx).Warn(
			"image file exceeds size bound; skipping download",
			"file_id", imageMeta.FileID,
			"file_size", imageMeta.FileSize,
			"max_image_bytes", maxBytes,
		)

		return nil, errors.Join(ErrImageRecognition, fmt.Errorf("%w: file reports %d bytes", vision.ErrImageTooLarge, imageMeta.FileSize))
	}

	file, err := b.api.GetFile(ctx, &t.GetFileParams{FileID: imageMeta.FileID})
	if err != nil {
		// The getFile request URL embeds the bot token; classify-and-discard
		// the raw cause before the error is joined and reaches logs or Sentry.
		return nil, errors.Join(ErrImageRecognition, safeerr.WrapTransport(errFileMetadata, err))
	}

	fileBytes, err := downloadFileWithContext(ctx, b.api.FileDownloadURL(file.FilePath), maxBytes)
	if err != nil {
		return nil, errors.Join(ErrImageRecognition, err)
	}

	return fileBytes, nil
}

// accountRecognitionUsage records recognizer token usage when the back-end
// reports it (model-free routes report none).
func (b *Bot) accountRecognitionUsage(recognition vision.Recognition) {
	if recognition.Usage != nil {
		b.stats.AddUsage(recognition.Usage.PromptTokens, recognition.Usage.CompletionTokens, recognition.Usage.TotalTokens, recognition.Usage.Cost)
	}
}

// describeImage downloads a Telegram image and returns its description from
// the named recognizer, using the shared bounded and sanitized fetch
// pipeline.
func (b *Bot) describeImage(ctx context.Context, imageMeta *state.ImageMeta, recognizer string) (string, error) {
	if imageMeta == nil {
		return "", ErrImageRecognition
	}

	if ctx == nil {
		ctx = b.ctx
	}

	fileBytes, err := b.fetchImageFile(ctx, imageMeta)
	if err != nil {
		return "", err
	}

	recognition, err := b.vision.Describe(ctx, recognizer, fileBytes)
	if err != nil {
		return "", errors.Join(ErrImageRecognition, err)
	}

	b.accountRecognitionUsage(recognition)

	b.loggerFromContext(ctx).Debug("image recognized", "file_id", imageMeta.FileID, "image_bytes", len(fileBytes), "description_length", len(recognition.Text))

	return recognition.Text, nil
}

// runtimeSettings reads the global runtime settings once for an operation
// that has no resolved chat config (commands). Without an admin service, or
// when the read fails, the defaults apply: the operation still runs, with a
// warning in the log.
func (b *Bot) runtimeSettings(ctx context.Context) adminconfig.RuntimeSettings {
	if b.admin == nil {
		return adminconfig.DefaultRuntimeSettings()
	}
	runtime, err := b.admin.ResolveRuntime(ctx)
	if err != nil {
		b.loggerFromContext(ctx).Warn("failed to read runtime settings, using defaults", "error", err)

		return adminconfig.DefaultRuntimeSettings()
	}

	return runtime
}

// resolveChatConfig resolves the per-chat configuration for a message.
// Without an admin service an unconfigured chat with the default runtime
// settings is returned with ok=true: callers treat the message as
// processable, matching deployments that run without operator-managed
// settings, and the limits match runtimeSettings instead of being zero (no
// processing deadline, a single tool round). Resolution failures skip the
// message (ok=false) — the same fail-closed semantics as before the split.
func (b *Bot) resolveChatConfig(ctx context.Context, message t.Message) (adminconfig.ResolvedChatConfig, bool) {
	if b.admin == nil {
		return adminconfig.ResolvedChatConfig{Runtime: adminconfig.DefaultRuntimeSettings()}, true
	}

	resolved, err := b.admin.ResolveChatConfig(ctx, message.Chat.ID)
	if err != nil {
		b.loggerFromContext(ctx).Warn("failed to resolve chat config", "chat_id", message.Chat.ID, "error", err)

		return adminconfig.ResolvedChatConfig{}, false
	}

	return resolved, true
}

// shouldProcessChatMessage reports whether the chat's mode answers the message
// directly. The character name is deliberately not a trigger: a message that
// only calls the bot by name is left to the proactive decision engine.
func (b *Bot) shouldProcessChatMessage(resolved adminconfig.ResolvedChatConfig, message t.Message) bool {
	switch resolved.InteractivityMode {
	case adminconfig.InteractivityMentionsOnly:
		return b.isMentionOfMe(message) || b.isPrivateWithMe(message)
	case adminconfig.InteractivityMentionsReplies:
		return b.isMentionOfMe(message) || b.isReplyToMe(message) || b.isPrivateWithMe(message)
	case adminconfig.InteractivityDisabled:
		return b.isAdminDM(&message)
	default:
		return false
	}
}

// errFileMetadata names Telegram getFile (metadata request) failures. Raw
// errors are never surfaced: the request URL embeds the bot token, so causes
// are discarded via safeerr and only the typed kind and ctx sentinels remain.
var errFileMetadata = errors.New("telegram file metadata request failed")

// errFileDownload names Telegram file-download failures. Raw transport errors
// are never surfaced: the download URL embeds the bot token, so causes are
// discarded via safeerr and only the typed kind and HTTP status remain.
var errFileDownload = errors.New("telegram file download failed")

// fileDownloadClient is the shared client for Telegram file downloads:
// environment-proxy aware, without http.DefaultClient's global sharing, and
// dropping connections that silently stop forwarding.
var fileDownloadClient = transport.NewDownloadHTTPClient()

// downloadFileWithContext downloads a Telegram Bot API file URL bounded by
// maxBytes. A non-positive maxBytes disables the bound (preserving the
// pre-bound behavior for direct struct construction); production wiring always
// passes the configured bound.
func downloadFileWithContext(ctx context.Context, fileURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot build request", errFileDownload)
	}

	resp, err := fileDownloadClient.Do(req)
	if err != nil {
		return nil, safeerr.WrapTransport(errFileDownload, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		// No unbounded drain: an endless or oversized error body must not
		// stall the caller or bypass the size bound. The deferred Close
		// discards the connection instead of reusing it.
		return nil, fmt.Errorf("%w: http status %d", errFileDownload, resp.StatusCode)
	}

	var reader io.Reader = resp.Body
	if maxBytes > 0 {
		reader = io.LimitReader(resp.Body, maxBytes+1)
	}

	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, safeerr.WrapTransport(errFileDownload, err)
	}

	if maxBytes > 0 && int64(len(data)) > maxBytes {
		// The size sentinel must survive on this path too: the reported
		// FileSize pre-check misses zero/underreported metadata, and the
		// streamed-body bound is the same condition for callers classifying
		// the error.
		return nil, errors.Join(errFileDownload, fmt.Errorf("%w: streamed body exceeds bound of %d bytes", vision.ErrImageTooLarge, maxBytes))
	}

	return data, nil
}

// gets a state message from Telego request context if previously stored by history middleware,
// otherwise creates it on the fly; its images follow the chat's resolved settings
func (b *Bot) getMessageDataFromRequestContextOrCreate(ctx *th.Context, message t.Message, isUserRequest bool, resolved adminconfig.ResolvedChatConfig) state.Message {
	if msgData, ok := ctx.Value(requestContextMessageDataKey).(state.Message); ok {
		msgData.IsUserRequest = isUserRequest
		b.hydrateRequestImages(ctx, &msgData, resolved)
		b.handlerLogger(ctx).Debug("message data retrieved from request context", "has_image", msgData.HasImage)

		return msgData
	}

	msgData := b.tgUserMessageToMessageData(b.handlerContext(ctx), message, isUserRequest)
	b.hydrateRequestImages(ctx, &msgData, resolved)
	b.handlerLogger(ctx).Debug("message data created on the fly", "has_image", msgData.HasImage)

	return msgData
}

// hydrateRequestImages describes the images of a triggering message under a
// processing deadline of its own: it runs before the turn starts, and the
// handler context has none.
func (b *Bot) hydrateRequestImages(ctx *th.Context, msg *state.Message, resolved adminconfig.ResolvedChatConfig) {
	hydrationCtx, cancel := b.withProcessingDeadline(b.handlerContext(ctx), resolved.Runtime.ProcessingTimeout)
	defer cancel()
	b.ensureMessageImageDescription(hydrationCtx, msg, imageRecognitionOf(resolved))
}
