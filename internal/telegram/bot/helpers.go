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

// reply makes newMessage an answer to originalMessage. A message without an ID
// (a turn that no message triggered, such as a scheduled task) has nothing to
// answer: Telegram rejects reply parameters for message 0, so none are set.
func (b *Bot) reply(originalMessage t.Message, newMessage *t.SendMessageParams) *t.SendMessageParams {
	if originalMessage.MessageID == 0 {
		return newMessage
	}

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

// imageRecognitionDisabledNote stands in for the description of an image while
// recognition is off.
const imageRecognitionDisabledNote = "🖼️ Image attached (recognition disabled)"

// imageCacheWriteTimeout bounds the cache write that follows a finished
// recognition; it runs detached from the turn context.
const imageCacheWriteTimeout = 5 * time.Second

// hydrateMessagesWithImageDescriptions fills in the image descriptions of a
// batch of messages and of the messages they quote, with the operation's image
// setting. The cache is read once for the whole batch, and the images it does
// not hold are described once per cache key: a quoted copy of an image shares
// its key with the original.
func (b *Bot) hydrateMessagesWithImageDescriptions(ctx context.Context, messages []state.Message, images llmcontext.ImageRecognition) []state.Message {
	result := make([]state.Message, len(messages))
	copy(result, messages)

	var pending []*state.Message
	for i := range result {
		pending = appendUndescribedImages(pending, &result[i])
	}
	b.describePendingImages(ctx, pending, images)

	return result
}

// decisionImageRecognitionOf is the image setting of the proactive decision
// context. While the operation's "Describe images before deciding" switch is
// off, the decision only reads descriptions the cache already holds: the
// recognizer runs after the decision, in the reaction or reply turn, for the
// images that turn answers.
func decisionImageRecognitionOf(resolved adminconfig.ResolvedChatConfig) llmcontext.ImageRecognition {
	images := imageRecognitionOf(resolved)
	images.CachedOnly = !resolved.DescribeImagesBeforeDeciding

	return images
}

// appendUndescribedImages adds msg and the messages it quotes that carry an
// image without a description to pending.
func appendUndescribedImages(pending []*state.Message, msg *state.Message) []*state.Message {
	for ; msg != nil; msg = msg.ReplyTo {
		if msg.HasImage && msg.ImageMeta != nil && msg.Image == "" {
			pending = append(pending, msg)
		}
	}

	return pending
}

// describePendingImages describes the pending images through one batch read of
// the cache and one recognition per distinct cache key. A cache failure is a
// miss, and a failed recognition leaves the image without a description. Off
// renders a placeholder without any download; a cached-only setting fills the
// descriptions from the cache alone, leaving an uncached image undescribed
// (never a placeholder) so that a later call that may recognize still does.
func (b *Bot) describePendingImages(ctx context.Context, pending []*state.Message, images llmcontext.ImageRecognition) {
	if len(pending) == 0 {
		return
	}
	if ctx == nil {
		ctx = b.ctx
	}

	if !images.Enabled {
		for _, msg := range pending {
			msg.Image = imageRecognitionDisabledNote
		}

		return
	}

	metas := make([]*state.ImageMeta, len(pending))
	for i, msg := range pending {
		metas[i] = msg.ImageMeta
	}
	cached, err := b.imageCache.GetMany(ctx, metas)
	if err != nil && ctx.Err() != nil {
		// The turn is over: describing every image would only fail and log
		// an error each. Any other cache error is a miss.
		b.loggerFromContext(ctx).Debug("image cache read ended with the context, skipping descriptions", "error", err, "images", len(metas))

		return
	}
	if err != nil {
		b.loggerFromContext(ctx).Warn("image cache read failed, treating the images as uncached", "error", err, "images", len(metas))
		cached = nil
	}

	// Group the misses by cache key, in first-seen order. An image without a
	// key cannot be shared and is its own group.
	var groups [][]*state.Message
	groupOf := make(map[string]int)
	for _, msg := range pending {
		key := msg.ImageMeta.CacheKey()
		if key != "" {
			if description, ok := cached[key]; ok {
				msg.Image = description

				continue
			}
			if index, seen := groupOf[key]; seen {
				groups[index] = append(groups[index], msg)

				continue
			}
			groupOf[key] = len(groups)
		}
		groups = append(groups, []*state.Message{msg})
	}
	if images.CachedOnly {
		return
	}

	for done, group := range groups {
		if err := ctx.Err(); err != nil {
			// The turn ended between two images: the rest would only fail
			// and log an error each.
			b.loggerFromContext(ctx).Debug("context ended during image hydration, skipping the remaining descriptions",
				"error", err, "images", len(groups)-done)

			return
		}

		description, ok := b.describeAndCacheImage(ctx, group[0].ImageMeta, images)
		if !ok {
			continue
		}
		for _, msg := range group {
			msg.Image = description
		}
	}
}

// ensureMessageImageDescription fills in the image description of one message
// and of the messages it quotes, with the operation's image setting (see
// describePendingImages for the off and cached-only variants), reading the
// cache image by image. Batches go through
// hydrateMessagesWithImageDescriptions.
func (b *Bot) ensureMessageImageDescription(ctx context.Context, msg *state.Message, images llmcontext.ImageRecognition) {
	if msg == nil {
		return
	}
	if ctx == nil {
		ctx = b.ctx
	}

	if msg.HasImage && msg.ImageMeta != nil && msg.Image == "" {
		b.describeSingleImage(ctx, msg, images)
	}

	if msg.ReplyTo != nil {
		b.ensureMessageImageDescription(ctx, msg.ReplyTo, images)
	}
}

// noChatModelText answers an explicit request while no model is selected:
// a fresh deployment's expected state until an admin picks one, so it is
// told to the user instead of reported as an error.
const noChatModelText = "No chat model is selected yet. An admin can pick one in the admin menu (🤖 Models)."

func (b *Bot) describeSingleImage(ctx context.Context, msg *state.Message, images llmcontext.ImageRecognition) {
	if !images.Enabled {
		msg.Image = imageRecognitionDisabledNote

		return
	}

	description, hit, err := b.imageCache.Get(ctx, msg.ImageMeta)
	if err != nil && ctx.Err() != nil {
		// The turn is over: describing the image would only fail and log an
		// error. Any other cache error is a miss.
		b.loggerFromContext(ctx).Debug("image cache read ended with the context, skipping the description", "error", err)

		return
	}
	if err != nil {
		b.loggerFromContext(ctx).Warn("image cache read failed, treating the image as uncached", "error", err)
		hit = false
	}
	if hit {
		msg.Image = description

		return
	}
	if images.CachedOnly {
		return
	}

	if description, ok := b.describeAndCacheImage(ctx, msg.ImageMeta, images); ok {
		msg.Image = description
	}
}

// describeAndCacheImage describes an image the cache did not hold with the
// operation's image setting and stores the description. It reports false when the
// image could not be described; a failed cache write is only logged.
func (b *Bot) describeAndCacheImage(ctx context.Context, meta *state.ImageMeta, images llmcontext.ImageRecognition) (string, bool) {
	description, err := b.describeImage(ctx, meta, images)
	switch {
	case errors.Is(err, llm.ErrModelNotConfigured):
		// No model selected: an operator state, not a defect.
		b.loggerFromContext(ctx).Debug("image not described: no model is selected", "file_id", meta.FileID)

		return "", false
	case err != nil:
		b.reportError(b.loggerFromContext(ctx), "failed to describe image", err, "file_id", meta.FileID)

		return "", false
	}

	// The description is already paid for: it is cached on a bounded context
	// detached from the turn's cancellation, so a turn that ends right after
	// the recognition does not pay for the same image again.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imageCacheWriteTimeout)
	err = b.imageCache.Set(writeCtx, meta, description)
	cancel()
	if err != nil {
		b.loggerFromContext(ctx).Warn("image cache write failed", "error", err)
	}
	b.loggerFromContext(ctx).Debug("image described", "file_id", meta.FileID, "description_length", len(description))

	return description, true
}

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
// the setting's recognizer, using the shared bounded and sanitized fetch
// pipeline. The setting's StepTimeout limits the download and the recognition
// separately.
func (b *Bot) describeImage(ctx context.Context, imageMeta *state.ImageMeta, images llmcontext.ImageRecognition) (string, error) {
	if imageMeta == nil {
		return "", ErrImageRecognition
	}

	if ctx == nil {
		ctx = b.ctx
	}

	downloadCtx, cancelDownload := b.withProcessingDeadline(ctx, images.StepTimeout)
	fileBytes, err := b.fetchImageFile(downloadCtx, imageMeta)
	cancelDownload()
	if err != nil {
		return "", err
	}

	recognitionCtx, cancelRecognition := b.withProcessingDeadline(ctx, images.StepTimeout)
	defer cancelRecognition()

	recognition, err := b.vision.Describe(recognitionCtx, images.Recognizer, fileBytes)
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

// hydrateRequestImages describes the images of a triggering message. It runs
// before the turn starts, on the handler context, which has no deadline: each
// download and each recognition of each image gets one processing timeout of
// its own, so a slow step leaves the later ones their full time.
func (b *Bot) hydrateRequestImages(ctx *th.Context, msg *state.Message, resolved adminconfig.ResolvedChatConfig) {
	images := imageRecognitionOf(resolved)
	images.StepTimeout = resolved.Runtime.ProcessingTimeout
	b.ensureMessageImageDescription(b.handlerContext(ctx), msg, images)
}
