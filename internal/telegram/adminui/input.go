package adminui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	t "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	core "telegram-ollama-reply-bot/internal/adminui"
	"telegram-ollama-reply-bot/internal/support/safeerr"
)

// downloadClient fetches uploaded prompt documents. The bound is enforced on
// actual downloaded bytes (32 KiB + 1), never on reported metadata.
var downloadClient = &http.Client{Timeout: 30 * time.Second}

// adminInputKind is what the input route does with a message.
type adminInputKind int

const (
	// adminInputNotRoute: the route does not match (not a private reply
	// from an admin to the bot).
	adminInputNotRoute adminInputKind = iota
	// adminInputCorrelated: matched by the pending prompt or the marker;
	// consumed as input.
	adminInputCorrelated
	// adminInputOrdinary: a positively ordinary reply; resumes the chain.
	adminInputOrdinary
	// adminInputUnclassifiable: nothing to classify by; consumed, fail closed.
	adminInputUnclassifiable
)

// classifyAdminInput is the single classification of the input route, shared
// by handleAdminInput and IsAdminInput so the two can never disagree. The
// order is load-bearing (see handleAdminInput). marked reports whether the
// replied-to text carries the marker.
func (a *Adapter) classifyAdminInput(message t.Message) (kind adminInputKind, marked bool) {
	// The route's own predicates, so the route and this check cannot drift.
	update, bg := t.Update{Message: &message}, context.Background()
	if !a.privateChat(bg, update) || !a.fromAdmin(bg, update) || !a.replyToBot(bg, update) {
		return adminInputNotRoute, false
	}

	reply := message.ReplyToMessage
	matched := a.manager.MatchesPendingInput(message.From.ID, reply.MessageID)
	marked = strings.HasPrefix(reply.Text, core.AdminInputMarker)

	switch {
	case matched || marked:
		return adminInputCorrelated, marked
	case reply.Text != "" || reply.RichMessage != nil:
		return adminInputOrdinary, marked
	default:
		return adminInputUnclassifiable, marked
	}
}

// IsAdminInput reports whether the input route would consume the message —
// a matched pending prompt, the marker, or the fail-closed case — rather than
// resume the chain. A message the route does not match is not admin input.
func (a *Adapter) IsAdminInput(message t.Message) bool {
	kind, _ := a.classifyAdminInput(message)

	return kind == adminInputCorrelated || kind == adminInputUnclassifiable
}

// handleAdminInput consumes replies to the bot's messages in admin DMs. The
// anti-leak contract, in load-bearing classification order:
//
//  1. Pending correlation first — a replied-to message ID matching the
//     session's pending prompt is the authoritative admin-input signal, so
//     the reply is consumed as input even when the marker text is absent or
//     altered, and can never fall through to the conversation pipeline.
//  2. The marker second — it covers replies to prompts whose pending is gone
//     (expired, cancelled, replaced, restart-orphaned): consumed safely.
//  3. An unmarked reply with visible replied-to text is positively ordinary
//     and resumes the chain unchanged. A rich message counts as visible: all
//     admin UI IO is plain text, so a rich message from the bot is always a
//     conversation reply (LLM answers are rich messages, and their wire form
//     carries no text field at all).
//  4. Anything unclassifiable fails closed — never the LLM.
func (a *Adapter) handleAdminInput(ctx *th.Context, message t.Message) error {
	kind, marked := a.classifyAdminInput(message)
	if kind == adminInputNotRoute || kind == adminInputOrdinary {
		// Ordinary conversation: resume the chain (history, stats, LLM).
		return ctx.Next(t.Update{Message: &message})
	}

	adminID := message.From.ID
	reply := message.ReplyToMessage

	if kind == adminInputCorrelated {
		input := core.ReplyInput{
			ReplyToMsgID:  reply.MessageID,
			TextAvailable: marked,
			Text:          message.Text,
			ReplyMsgID:    message.MessageID,
		}
		if message.Document != nil {
			document, err := a.downloadDocument(ctx, message.Document)
			if err != nil {
				a.logger.Warn("admin ui document download failed", "admin_id", adminID, "error", err)
				a.sendPlain(ctx, adminID, "Failed to download the document. Try again.")

				return nil
			}
			input.Document = document
			input.Text = ""
		}

		outcome, err := a.controller.HandleReply(ctx, adminID, input)
		if err != nil {
			a.logger.Error("admin ui input failed", "admin_id", adminID, "error", err)

			return nil
		}
		a.applyOutcome(ctx, adminID, outcome)

		return nil
	}

	// The replied-to message's content is unavailable (stripped content,
	// textless media stubs): fail closed — never the LLM.
	outcome, err := a.controller.HandleReply(ctx, adminID, core.ReplyInput{
		ReplyToMsgID:  reply.MessageID,
		TextAvailable: false,
		ReplyMsgID:    message.MessageID,
	})
	if err != nil {
		a.logger.Error("admin ui input classification failed", "admin_id", adminID, "error", err)

		return nil
	}
	a.applyOutcome(ctx, adminID, outcome)

	return nil
}

// errAdminFileMetadata names Telegram getFile (metadata) failures in the
// admin upload path. Raw errors are never surfaced: request URLs embed the
// bot token, so causes are discarded via safeerr and only the typed kind
// remains.
var errAdminFileMetadata = errors.New("telegram file metadata request failed")

// errAdminFileDownload names Telegram file-download failures in the admin
// upload path, sanitized the same way.
var errAdminFileDownload = errors.New("telegram file download failed")

// downloadDocument fetches an admin upload bounded to MaxAdminUploadBytes+1
// actual bytes: a full over-limit read means oversized content, immune to
// absent or understated FileSize metadata. A declared size above the bound
// is refused without any download. The per-kind limit, the extension and the
// UTF-8 check are the controller's job.
func (a *Adapter) downloadDocument(ctx *th.Context, document *t.Document) (*core.DocumentInput, error) {
	if document.FileSize > core.MaxAdminUploadBytes {
		return &core.DocumentInput{Filename: document.FileName, Oversized: true}, nil
	}

	file, err := a.api.GetFile(ctx, &t.GetFileParams{FileID: document.FileID})
	if err != nil {
		return nil, safeerr.WrapTransport(errAdminFileMetadata, err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.api.FileDownloadURL(file.FilePath), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot build request", errAdminFileDownload)
	}

	response, err := downloadClient.Do(request)
	if err != nil {
		return nil, safeerr.WrapTransport(errAdminFileDownload, err)
	}
	defer response.Body.Close() //nolint:errcheck // read-side cleanup

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: http status %d", errAdminFileDownload, response.StatusCode)
	}

	content, err := io.ReadAll(io.LimitReader(response.Body, core.MaxAdminUploadBytes+1))
	if err != nil {
		return nil, safeerr.WrapTransport(errAdminFileDownload, err)
	}

	return &core.DocumentInput{
		Filename: document.FileName,
		Content:  content,
	}, nil
}
