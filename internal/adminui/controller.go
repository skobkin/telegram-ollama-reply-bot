package adminui

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/statistics/pngreport"
	"telegram-ollama-reply-bot/internal/stickers"
)

// AdminInputMarker prefixes every admin input request message the adapter
// sends; correlated replies are matched by it plus the pending state.
const AdminInputMarker = "⚙️ Admin input"

// PromptBodyLimit is the hard cap on prompt bodies accepted from uploads and
// text input (32 KiB, enforced on actual bytes — the adapter additionally
// bounds the document download itself).
const PromptBodyLimit = adminconfig.PromptBodyLimit

// MaxAdminUploadBytes bounds the admin document download itself: the largest
// of every upload kind's own limit. The controller enforces the per-kind
// limit on the bytes actually read.
const MaxAdminUploadBytes = max(PromptBodyLimit, stickers.MaxUploadBytes)

// Answer texts for callback acknowledgements (exact-once answering is the
// adapter's job; the controller only decides the text).
const (
	AnswerSilent   = ""
	AnswerUnknown  = "Unknown action"
	AnswerDenied   = "Not authorized"
	AnswerMenuGone = "This menu is no longer active — open /admin"
)

// msgProfileGone is the acknowledgement and notice for a pick of a custom
// profile that was deleted after the picker was drawn.
const msgProfileGone = "This profile no longer exists"

// Feedback messages for consumed admin inputs (never reach the LLM).
const (
	msgInputInactive      = "This input request is no longer active. Open /admin to continue."
	msgUnmatchedReply     = "This reply could not be matched to an active admin input and was not processed."
	msgChatSharedInactive = "This chat selection is no longer active. Open /admin to continue."
	msgChatSharedDone     = "This chat selection was already processed."
	// Chat-picker keyboard removal acknowledgements: the removal rides on a
	// short message (sendMessage requires non-empty text), so its text doubles
	// as the feedback line. Exported: the adapter needs the closure line for
	// a picker send whose pending died in flight.
	MsgPickerReceived = "Chat selection received."
	MsgPickerClosed   = "Chat selection closed."
	noticeMenuUpdated = "Menu updated."
)

var (
	// ErrMsgMismatch means the callback arrived on a message that is not the
	// session's active menu message.
	ErrMsgMismatch = errors.New("callback message does not match the active menu")
	// errInvalidArg means the callback decoded but carried unusable
	// arguments; it maps to an "Unknown action" toast without any writes.
	errInvalidArg = errors.New("invalid callback argument")
)

// InputRequest asks the adapter to send a correlated ForceReply prompt. The
// message ID of the sent message must be recorded via
// Manager.SetPendingPromptMsgID immediately after the send, keyed to the
// committing session plus PendingID so a replaced pending — or a replaced
// session whose pendings reuse the same IDs — can never be stamped by a late
// send. Retry prompts after invalid input carry the SAME pending's ID.
type InputRequest struct {
	PendingID   uint64
	Text        string
	Placeholder string
}

// PickerRequest asks the adapter to send the chat-picker reply keyboard;
// PendingID keys its correlation exactly like InputRequest.
type PickerRequest struct {
	PendingID uint64
	RequestID int
	Text      string
}

// TextMessage asks the adapter to send a plain message (input feedback,
// small prompt views).
type TextMessage struct {
	Text string
}

// VerifyChat asks the adapter to verify a chat via GetChat and then call
// CompleteChatAdd with the result (nil-entry semantics are handled by the
// caller constructing a minimal entry).
type VerifyChat struct {
	ChatID int64
}

// Outcome is everything the adapter must perform after one controller call:
// the callback acknowledgement text (callbacks only), the committed render
// (apply through Manager.ApplyRender), and side-effect requests in any order
// after the acknowledgement and render.
type Outcome struct {
	Answer       string
	Render       *Render
	Session      *Session
	Input        *InputRequest
	Picker       *PickerRequest
	Document     *DocumentPayload
	Photo        *PhotoPayload
	Message      *TextMessage
	Verify       *VerifyChat
	DeleteMsgIDs []int
	// CloseMenuMsgID is the menu message of a just-closed session. The adapter
	// deletes it after any render still in flight; zero means nothing closed.
	CloseMenuMsgID int
	// Archive requests a long-running sticker ZIP export. The adapter applies
	// the rest of the outcome first, then runs Controller.RunStickerArchive
	// outside every session lock and applies the outcome it returns.
	Archive *StickerArchiveJob
	// DropPicker removes the chat-picker reply keyboard, with the text as the
	// acknowledgement line. Empty keeps the keyboard: in particular, a stale
	// or mismatched chat selection must never dismiss a newer active picker.
	DropPicker string
	// Reopened reports that the operation fell back to opening a fresh
	// dashboard over the previous session — Cancel with nothing pending (or
	// against a dead session). The adapter re-anchors menu re-creation for
	// it exactly as for /admin: a dead previous session makes the fallback
	// edit the buried menu in place, and admin-UI sends publish no events of
	// their own.
	Reopened bool
}

// fx accumulates the side effects a verb handler requests; it is discarded
// when the handler fails.
type fx struct {
	// answer is the callback acknowledgement text (a toast); empty answers
	// silently.
	answer     string
	input      *InputRequest
	picker     *PickerRequest
	document   *DocumentPayload
	photo      *PhotoPayload
	message    *TextMessage
	verify     *VerifyChat
	deletes    []int
	dropPicker string
	archive    *StickerArchiveJob
}

func (f fx) outcome() Outcome {
	return Outcome{
		Answer:       f.answer,
		Input:        f.input,
		Picker:       f.picker,
		Document:     f.document,
		Photo:        f.photo,
		Message:      f.message,
		Verify:       f.verify,
		DeleteMsgIDs: f.deletes,
		DropPicker:   f.dropPicker,
		Archive:      f.archive,
	}
}

// foldPickerRemoval turns an orphaned chat-picker keyboard marker into the
// removal effect. The removal must carry non-empty text, so a feedback line
// already queued for the outcome doubles as the acknowledgement; otherwise a
// neutral closure line is used. An explicitly set DropPicker (the acceptance
// acknowledgement) wins.
func foldPickerRemoval(outcome *Outcome, orphaned bool) {
	if !orphaned || outcome.DropPicker != "" {
		return
	}

	if outcome.Message != nil {
		outcome.DropPicker = outcome.Message.Text
		outcome.Message = nil

		return
	}

	outcome.DropPicker = MsgPickerClosed
}

// ReplyInput is one reply in an admin DM to a bot message, already
// classified by the adapter (marker present, or unclassifiable). The
// controller decides whether it matches a live pending input.
type ReplyInput struct {
	// ReplyToMsgID is the message being replied to (pending correlation).
	ReplyToMsgID int
	// TextAvailable reports whether the replied-to message text was
	// available for classification; when false the controller fails closed.
	TextAvailable bool
	// Text is the reply's text payload (may be empty for documents).
	Text string
	// Document is the reply's downloaded document payload, if any.
	Document *DocumentInput
	// ReplyMsgID is the reply's own message ID (cleanup target).
	ReplyMsgID int
}

// DocumentInput is a downloaded prompt document.
type DocumentInput struct {
	Filename string
	Content  []byte
	// Oversized reports that the document was refused without a download
	// because its declared size already exceeds MaxAdminUploadBytes.
	Oversized bool
}

// ChatSharedInput is a chat-selection response mapped from the Telegram
// ChatShared payload.
type ChatSharedInput struct {
	RequestID int
	ChatID    int64
	Title     string
	Username  string
}

// ModelDiscovery lists the model IDs offered for one settings picker. The
// wiring narrows a backend's list by the capabilities it advertises, which is
// best-effort: a listed model is not guaranteed to serve the feature well, so
// manual entry always stays available. Errors are reported to the admin as
// picker unavailability and never echo transport details.
type ModelDiscovery interface {
	ListModels(ctx context.Context) ([]string, error)
}

// ControllerOptions carries the optional wiring of the controller. Zero
// values keep every new feature inert: no discovery providers means
// manual-entry-only pickers, an empty Deployment.ImageRecognitionEndpoint names
// the main connector.
type ControllerOptions struct {
	// ChatModels serves the generation and summarize model pickers (the
	// backend that serves both features).
	ChatModels ModelDiscovery
	// ImageModels serves the image-recognition model picker: the dedicated
	// image service when one is configured, else the shared connection.
	ImageModels ModelDiscovery
	// SystemOneModels serves the decision model picker. Nil (or a nil
	// client) means the decision backend is unconfigured and pickers show
	// discovery as unavailable.
	SystemOneModels ModelDiscovery
	// ImageGenerationModels serves the image generation model picker. Nil
	// means no generation backend is configured.
	ImageGenerationModels ModelDiscovery
	// Deployment holds what this deployment cannot offer: hidden settings,
	// unusable options with their reasons, and the recognizer endpoint shown
	// on the Images status line. The web admin UI reads the same value.
	Deployment adminconfig.Deployment
	// StatsReport renders the PNG report attached to the statistics export.
	// Nil keeps the export JSON-only.
	StatsReport StatsReportRenderer
	// StatsPersistence acknowledges statistics resets durably. Nil keeps
	// resets as plain in-memory notices.
	StatsPersistence StatsPersister
	// ToolStatsReport renders the PNG attached to the tool statistics
	// export. Nil keeps that export JSON-only.
	ToolStatsReport ToolReportRenderer
	// Stickers manages the sticker catalog. Nil hides the Stickers entry
	// and makes every sticker verb inert.
	Stickers StickerAdmin
	// Profiles resolves built-in and custom interaction profiles (the
	// interactivity catalog). Nil serves the built-ins only, so no custom
	// profile is offered or accepted.
	Profiles ProfileCatalog
	// PrivacyModeBlocks reports whether Telegram's privacy mode keeps the
	// configured proactive participation from seeing group messages. Nil
	// never warns.
	PrivacyModeBlocks func(context.Context) bool
	// LiveStatus computes the live history and alerts block shown on the
	// statistics screen, once per render. Nil keeps the screen to the
	// general counters. The block is never persisted or exported.
	LiveStatus func(context.Context) statistics.LiveStatus
	// Audit receives the statistics resets made from the menu (#117);
	// configuration changes are recorded by the configuration service. Nil
	// turns it off.
	Audit audit.Recorder
	// Logger receives audit failures; nil uses slog.Default().
	Logger *slog.Logger
}

// ControllerOption mutates ControllerOptions at wiring time.
type ControllerOption func(*ControllerOptions)

// WithAuditRecorder sets the recorder of statistics resets and the logger of
// its failures (#117).
func WithAuditRecorder(recorder audit.Recorder, logger *slog.Logger) ControllerOption {
	return func(o *ControllerOptions) {
		o.Audit, o.Logger = recorder, logger
	}
}

// WithUnavailableOption marks one option of an enum or list field as
// unusable in this deployment, with the reason the editor shows.
func WithUnavailableOption(field, value, reason string) ControllerOption {
	return func(o *ControllerOptions) {
		o.Deployment.MarkUnavailable(field, value, reason)
	}
}

// WithDeployment sets the whole deployment description at once. Options
// applied after it add to it.
func WithDeployment(d adminconfig.Deployment) ControllerOption {
	return func(o *ControllerOptions) {
		// Copy the map: later options must not write into the caller's.
		deployment := d
		if d.Unavailable != nil {
			deployment.Unavailable = make(map[string]map[string]string, len(d.Unavailable))
			for field, options := range d.Unavailable {
				deployment.Unavailable[field] = maps.Clone(options)
			}
		}
		o.Deployment = deployment
	}
}

// StatsReportRenderer renders the PNG report presenter for one snapshot
// (internal/statistics/pngreport). The seam keeps the chart dependency
// injectable: tests exercise the JSON-only path and failing renderers
// without a chart library in play.
type StatsReportRenderer func(pngreport.Report) ([]byte, error)

// WithModelDiscovery wires the per-feature backend discovery providers.
func WithModelDiscovery(chat, image, systemOne ModelDiscovery) ControllerOption {
	return func(o *ControllerOptions) {
		o.ChatModels, o.ImageModels, o.SystemOneModels = chat, image, systemOne
	}
}

// WithImageGenerationDiscovery wires the image generation model picker.
func WithImageGenerationDiscovery(discovery ModelDiscovery) ControllerOption {
	return func(o *ControllerOptions) {
		o.ImageGenerationModels = discovery
	}
}

// WithStatsReport wires the PNG report renderer for the statistics export.
func WithStatsReport(render StatsReportRenderer) ControllerOption {
	return func(o *ControllerOptions) {
		o.StatsReport = render
	}
}

// ProfileCatalog is the interaction profile catalog the menu reads
// (*interactivity.Catalog): the profile picker lists the custom profiles it
// holds, and confirmations re-check a pick against it.
type ProfileCatalog interface {
	Lookup(id adminconfig.InteractionProfile) (interactivity.Profile, bool)
	List() []interactivity.Profile
}

// WithProfileCatalog wires the interaction profile catalog (#163).
func WithProfileCatalog(catalog ProfileCatalog) ControllerOption {
	return func(o *ControllerOptions) {
		o.Profiles = catalog
	}
}

// WithPrivacyModeCheck wires the dashboard's privacy mode warning.
func WithPrivacyModeCheck(blocks func(context.Context) bool) ControllerOption {
	return func(o *ControllerOptions) {
		o.PrivacyModeBlocks = blocks
	}
}

// WithLiveStatus wires the statistics screen's live history and alerts
// block.
func WithLiveStatus(fn func(context.Context) statistics.LiveStatus) ControllerOption {
	return func(o *ControllerOptions) {
		o.LiveStatus = fn
	}
}

// WithImageRecognitionEndpoint names where the OpenAI-compatible recognizer
// connects, shown on the Images status line.
func WithImageRecognitionEndpoint(endpoint string) ControllerOption {
	return func(o *ControllerOptions) {
		o.Deployment.ImageRecognitionEndpoint = endpoint
	}
}

// WithHiddenWebSearch hides the web search setting (no search backend is
// configured).
func WithHiddenWebSearch() ControllerOption {
	return func(o *ControllerOptions) {
		o.Deployment.HideWebSearch = true
	}
}

// WithHiddenImageGeneration hides the image generation settings (no
// generation backend is configured).
func WithHiddenImageGeneration() ControllerOption {
	return func(o *ControllerOptions) {
		o.Deployment.HideImageGeneration = true
	}
}

// Controller orchestrates adminconfig operations into screens, session
// transitions, and adapter effects. It performs no IO itself: store access
// happens inside Manager.Apply commits, Telegram IO is expressed as Outcome
// effects. The package doc in callback.go describes the layering.
type Controller struct {
	manager  *Manager
	service  *adminconfig.Service
	adminIDs []int64
	stats    *statistics.Collector
	opts     ControllerOptions
	started  time.Time
}

// NewController wires the controller. stats may be nil (the statistics screen
// then reports unavailability); opts may be empty.
func NewController(manager *Manager, service *adminconfig.Service, adminIDs []int64, stats *statistics.Collector, opts ...ControllerOption) *Controller {
	options := ControllerOptions{}
	for _, opt := range opts {
		opt(&options)
	}

	return &Controller{
		manager:  manager,
		service:  service,
		adminIDs: adminIDs,
		stats:    stats,
		opts:     options,
		started:  manager.Now(),
	}
}

// discoveryFor returns the discovery provider serving a model field's
// picker, or nil when the feature has no wired backend list.
func (c *Controller) discoveryFor(field string) ModelDiscovery {
	switch field {
	case "chat_model", "summarize_model":
		return c.opts.ChatModels
	case "image_recognition_model":
		return c.opts.ImageModels
	case "systemone_model":
		return c.opts.SystemOneModels
	case "image_generation_model":
		return c.opts.ImageGenerationModels
	default:
		return nil
	}
}

// IsAdmin reports whether the user may use the admin UI at all.
func (c *Controller) IsAdmin(userID int64) bool {
	for _, id := range c.adminIDs {
		if id == userID {
			return true
		}
	}

	return false
}

// OpenDashboard starts a fresh admin session (replacing any previous one) and
// returns its first render. Render.MsgID carries the previous session's
// message ID (0 when unknown) so the adapter can edit instead of sending.
// A live picker keyboard of the replaced session is orphaned by the
// replacement (its pending dies with the session), so the outcome removes it.
func (c *Controller) OpenDashboard(ctx context.Context, adminID int64) (Outcome, error) {
	oldMsgID := 0
	pickerLive := false
	if old := c.manager.Session(adminID); old != nil {
		_, _, oldMsgID, _ = old.DetachedSnapshot()
		pickerLive = old.LivePickerKeyboard()
	}

	session := c.manager.Replace(adminID, ScreenState{Kind: ScreenDashboard})

	// Snapshot under the session lock: the fresh session is already visible
	// to concurrent updates (a stale button press can commit a notice and
	// bump Seq/Epoch the moment Replace returns).
	seq, state, _, epoch := session.Snapshot()

	screen, err := c.buildScreen(ctx, seq, state)
	if err != nil {
		return Outcome{}, err
	}

	render := &Render{
		AdminID: adminID,
		Epoch:   epoch,
		Seq:     seq,
		MsgID:   oldMsgID,
		Screen:  state,
		Built:   screen,
	}

	outcome := Outcome{Session: session, Render: render}
	if pickerLive {
		outcome.DropPicker = MsgPickerClosed
	}

	return outcome, nil
}

// RecreateMenu rebuilds the current screen from fresh store data and hands
// it to the manager's gated re-create path: send receives a presentation
// render (fresh epoch, current screen, Seq untouched) plus the committing
// session, and performs the Telegram IO. Used by the adapter to bring a
// menu buried under newer chat messages back into view. Non-admins are
// silent no-ops; a suppressed re-creation (live pending input) reports
// ErrRecreateSuppressed so the caller can keep its schedule alive; gone,
// detached, expired sessions and screen-build failures return errors for
// the caller to log.
func (c *Controller) RecreateMenu(ctx context.Context, adminID int64, send func(render *Render, session *Session) error) error {
	if !c.IsAdmin(adminID) {
		return nil
	}

	return c.manager.RecreateRender(adminID, func(render *Render, session *Session) error {
		screen, err := c.buildScreen(ctx, render.Seq, render.Screen)
		if err != nil {
			return err
		}
		render.Built = screen

		return send(render, session)
	})
}

// Cancel cancels any live pending input or confirmation; with nothing
// pending — or against a dead (replaced, expired, gone) session — it
// reopens the dashboard (the /cancel chosen default) and marks the outcome
// Reopened.
func (c *Controller) Cancel(ctx context.Context, adminID int64) (Outcome, error) {
	if !c.IsAdmin(adminID) {
		return Outcome{}, nil
	}

	var effects fx
	hadPending := false
	result, err := c.manager.Apply(adminID, 0, func(s *Session) error {
		if s.Pending == nil && s.Confirm == nil {
			return nil
		}
		hadPending = true
		if s.Pending != nil && s.Pending.PromptMsgID != 0 {
			effects.deletes = append(effects.deletes, s.Pending.PromptMsgID)
		}
		s.dropPending()
		// A confirmation screen without its confirmation has no working
		// buttons: leave it, as the Cancel button does.
		if s.Screen.Kind == ScreenConfirm {
			s.PopScreen()
		}
		s.Confirm = nil
		s.setNotice(NoticeInfo, "Cancelled.")
		s.MarkRerender()

		return nil
	})
	if err != nil || !hadPending {
		outcome, openErr := c.OpenDashboard(ctx, adminID)
		outcome.Reopened = true

		return outcome, openErr
	}

	outcome := effects.outcome()
	outcome.Message = &TextMessage{Text: "Cancelled."}
	c.attachRender(ctx, &outcome, result)

	return outcome, nil
}

// HandleCallback processes one admin UI callback. The returned Outcome.Answer
// is the single acknowledgement text; everything else happens in the UI.
func (c *Controller) HandleCallback(ctx context.Context, adminID int64, msgID int, data string) (Outcome, error) {
	if !c.IsAdmin(adminID) {
		return Outcome{Answer: AnswerDenied}, nil
	}

	// Configuration writes made from here are audited as Telegram changes.
	ctx = audit.WithSource(ctx, audit.SourceTelegram)

	action, err := DecodeAction(data)
	if err != nil {
		// A malformed callback is a handled outcome (toast), not a propagated
		// error — the caller already has its single acknowledgement.
		return Outcome{Answer: AnswerUnknown}, nil //nolint:nilerr
	}

	// Closing is not tied to the sequence number: whatever the menu shows, the
	// admin wants it gone.
	if action.Verb == VerbClose {
		return c.closeMenu(adminID, msgID), nil
	}

	var effects fx
	result, err := c.manager.Apply(adminID, action.Seq, func(s *Session) error {
		if msgID != 0 && s.MsgID != 0 && msgID != s.MsgID {
			return ErrMsgMismatch
		}

		return c.handleVerb(ctx, adminID, s, action, &effects)
	})
	switch {
	case err == nil:
		outcome := effects.outcome()
		c.attachRender(ctx, &outcome, result)

		return outcome, nil
	case errors.Is(err, ErrSessionGone), errors.Is(err, ErrSessionExpired),
		errors.Is(err, ErrDetached), errors.Is(err, ErrMsgMismatch):
		return Outcome{Answer: AnswerMenuGone}, nil
	case errors.Is(err, ErrSeqStale):
		return c.notice(ctx, adminID, NoticeInfo, noticeMenuUpdated), nil
	case errors.Is(err, errInvalidArg):
		return Outcome{Answer: AnswerUnknown}, nil
	default:
		return c.notice(ctx, adminID, NoticeWarning, "Failed: "+err.Error()), nil
	}
}

// closeMenu ends the session whose menu was pressed and reports what has to be
// removed from the chat.
func (c *Controller) closeMenu(adminID int64, msgID int) Outcome {
	gone := Outcome{Answer: AnswerMenuGone}

	session, live := c.manager.ActiveSession(adminID)
	if !live {
		return gone
	}
	if _, _, menuMsgID, _ := session.DetachedSnapshot(); msgID != 0 && menuMsgID != 0 && msgID != menuMsgID {
		return gone
	}
	closed, ok := c.manager.CloseSession(session)
	if !ok {
		return gone
	}

	outcome := Outcome{Session: session, CloseMenuMsgID: closed.MenuMsgID}
	if outcome.CloseMenuMsgID == 0 {
		outcome.CloseMenuMsgID = msgID
	}
	if closed.PromptMsgID != 0 {
		outcome.DeleteMsgIDs = []int{closed.PromptMsgID}
	}
	if closed.PickerLive {
		outcome.DropPicker = MsgPickerClosed
	}

	return outcome
}

// HandleReply processes a reply in an admin DM that the adapter classified
// as admin-input-related (marker present or unclassifiable). It never lets
// the reply reach ordinary conversation handling.
func (c *Controller) HandleReply(ctx context.Context, adminID int64, in ReplyInput) (Outcome, error) {
	if !c.IsAdmin(adminID) {
		return Outcome{}, nil
	}

	// Configuration writes made from here are audited as Telegram changes.
	ctx = audit.WithSource(ctx, audit.SourceTelegram)

	var effects fx
	result, err := c.manager.Apply(adminID, 0, func(s *Session) error {
		return c.processReply(ctx, adminID, s, in, &effects)
	})
	if err != nil {
		if errors.Is(err, ErrSessionGone) || errors.Is(err, ErrSessionExpired) || errors.Is(err, ErrDetached) {
			return Outcome{Message: &TextMessage{Text: msgInputInactive}}, nil
		}

		return Outcome{Message: &TextMessage{Text: "Failed: " + err.Error()}}, nil
	}

	outcome := effects.outcome()
	c.attachRender(ctx, &outcome, result)

	return outcome, nil
}

// HandleChatShared processes a chat-selection response in an admin DM. All
// such responses are consumed: a live matching pending triggers GetChat
// verification (Verify effect), everything else gets an inactive notice. The
// reply keyboard is removed only when the selection is accepted or its
// pending has expired — a stale or mismatched selection must not dismiss a
// newer, still-active picker.
func (c *Controller) HandleChatShared(_ context.Context, adminID int64, in ChatSharedInput) (Outcome, error) {
	if !c.IsAdmin(adminID) {
		return Outcome{}, nil
	}

	var effects fx
	result, err := c.manager.Apply(adminID, 0, func(s *Session) error {
		p := s.Pending
		if p != nil && p.Expired(c.manager.Now()) {
			// Expired pendings still consume the selection. dropPending
			// orphans a live picker keyboard, and foldPickerRemoval turns the
			// notice into that keyboard's removal acknowledgement; for any
			// other pending the notice stands alone.
			s.dropPending()
			effects.message = &TextMessage{Text: msgChatSharedInactive}

			return nil
		}

		switch {
		case p == nil, p.Kind != PendingChatPicker:
			effects.message = &TextMessage{Text: msgChatSharedInactive}
		case p.RequestID == 0:
			effects.message = &TextMessage{Text: msgChatSharedDone}
		case p.RequestID != in.RequestID:
			effects.message = &TextMessage{Text: msgChatSharedInactive}
		default:
			// Accepted: consume the request one-shot so duplicates fall into
			// the "already processed" branch above, and remove the reply
			// keyboard before the verification runs.
			s.orphanPickerKeyboard()
			p.RequestID = 0
			p.ScopeChatID = in.ChatID
			p.PromptMsgID = 0
			effects.dropPicker = MsgPickerReceived
			effects.verify = &VerifyChat{ChatID: in.ChatID}
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, ErrSessionGone) || errors.Is(err, ErrSessionExpired) || errors.Is(err, ErrDetached) {
			return Outcome{Message: &TextMessage{Text: msgChatSharedInactive}}, nil
		}

		return Outcome{Message: &TextMessage{Text: "Failed: " + err.Error()}}, nil
	}

	outcome := effects.outcome()
	foldPickerRemoval(&outcome, result.PickerOrphaned)

	return outcome, nil
}

// CompleteChatAdd finishes an add-chat flow after GetChat verification:
// catalog registration, allowlist membership, and navigation to the new chat
// card. It fails closed (no store writes) unless the session still awaits
// this exact completion.
func (c *Controller) CompleteChatAdd(ctx context.Context, adminID int64, entry adminconfig.ChatCatalogEntry, verified bool) (Outcome, error) {
	if !c.IsAdmin(adminID) {
		return Outcome{}, nil
	}

	// Configuration writes made from here are audited as Telegram changes.
	ctx = audit.WithSource(ctx, audit.SourceTelegram)

	var effects fx
	result, err := c.manager.Apply(adminID, 0, func(s *Session) error {
		p := s.Pending
		if p == nil || p.Kind != PendingChatPicker || p.RequestID != 0 || p.ScopeChatID != entry.ChatID {
			effects.message = &TextMessage{Text: msgChatSharedInactive}

			return nil
		}

		if err := c.service.RegisterChat(ctx, entry); err != nil {
			return err
		}
		if err := c.service.SetAllowlist(ctx, entry.ChatID, true, adminID); err != nil {
			return err
		}

		s.dropPending() // the pending is consumed; dropPending keeps the discipline uniform
		s.PushScreen(ScreenState{Kind: ScreenHub, ChatID: entry.ChatID})
		if verified {
			s.setNotice(NoticeSuccess, "Added to allowlist.")
		} else {
			s.setNotice(NoticeWarning, "Added manually (unverified).")
		}
		s.MarkRerender()

		return nil
	})
	if err != nil {
		if errors.Is(err, ErrSessionGone) || errors.Is(err, ErrSessionExpired) || errors.Is(err, ErrDetached) {
			return Outcome{Message: &TextMessage{Text: msgChatSharedInactive}}, nil
		}

		return Outcome{Message: &TextMessage{Text: "Failed: " + err.Error()}}, nil
	}

	outcome := effects.outcome()
	c.attachRender(ctx, &outcome, result)

	return outcome, nil
}

// notice commits a notice-only re-render of the current screen (stale
// callbacks, operation failures).
func (c *Controller) notice(ctx context.Context, adminID int64, kind NoticeKind, text string) Outcome {
	result, err := c.manager.Apply(adminID, 0, func(s *Session) error {
		s.setNotice(kind, text)
		s.MarkRerender()

		return nil
	})
	if err != nil {
		return Outcome{Answer: AnswerMenuGone}
	}

	outcome := Outcome{Answer: AnswerSilent, Session: result.Session}
	c.attachRender(ctx, &outcome, result)

	return outcome
}

// attachRender builds the presentation screen for a committed render and
// attaches it to the outcome. The committing session is attached even
// without a render: the adapter's post-IO correlation (prompt stamps, menu
// adoption) is keyed to the session that committed, never to "whatever
// session is live now". Build failures leave the render unset: the state is
// committed but the visible message stays as-is (fail-safe).
func (c *Controller) attachRender(ctx context.Context, outcome *Outcome, result ApplyResult) {
	if result.Session != nil {
		outcome.Session = result.Session
	}
	foldPickerRemoval(outcome, result.PickerOrphaned)
	if result.Render == nil {
		return
	}

	screen, err := c.buildScreen(ctx, result.Render.Seq, result.Render.Screen)
	if err != nil {
		return
	}

	result.Render.Built = screen
	outcome.Render = result.Render
}

// handleVerb dispatches one decoded callback action inside the session lock.
// Handlers touch the store first and session state last (the Apply fn
// discipline) and signal screen changes via MarkRerender; pure-output verbs
// (prompt views/downloads) change no session state, keeping the visible
// keyboard's sequence valid.
func (c *Controller) handleVerb(ctx context.Context, adminID int64, s *Session, action Action, fx *fx) error {
	now := c.manager.Now()

	switch action.Verb {
	case VerbHome:
		if s.Screen.Kind == ScreenDashboard {
			return clearNotice(s)
		}
		s.ResetToRoot()
		s.MarkRerender()

		return nil

	case VerbCatalog:
		return c.handleCatalogVerb(ctx, s, action, fx, now)

	case VerbChat:
		if len(action.Args) != 1 {
			return errInvalidArg
		}
		chatID, err := strconv.ParseInt(action.Args[0], 10, 64)
		if err != nil {
			return errInvalidArg
		}
		s.PushScreen(ScreenState{Kind: ScreenHub, ChatID: chatID})
		s.MarkRerender()

		return nil

	case VerbGlobalSet:
		s.PushScreen(ScreenState{Kind: ScreenHub})
		s.MarkRerender()

		return nil

	case VerbSection:
		if len(action.Args) != 1 {
			return errInvalidArg
		}
		section, ok := adminconfig.SectionByCode(action.Args[0])
		if !ok || !section.AvailableIn(s.Screen.ChatID == 0) {
			return errInvalidArg
		}
		// Top-level sections open from the hub, children from their parent.
		fromHub := s.Screen.Kind == ScreenHub && section.Parent == ""
		fromParent := s.Screen.Kind == ScreenSection && section.Parent != "" && s.Screen.Section == section.Parent
		if !fromHub && !fromParent {
			return errInvalidArg
		}
		s.PushScreen(ScreenState{Kind: ScreenSection, Section: action.Args[0], ChatID: s.Screen.ChatID})
		s.MarkRerender()

		return nil

	case VerbField:
		name, _, err := fieldFromArgs(s, action)
		if err != nil {
			return err
		}
		editor := ScreenState{Kind: ScreenFieldEditor, Field: name, ChatID: scopeFromScreen(s)}
		if adminconfig.IsProfileField(name) {
			editor.Profiles = c.customProfileIDs()
		}
		s.PushScreen(editor)
		s.MarkRerender()

		return nil

	case VerbValue:
		return c.handleValueVerb(ctx, adminID, s, action)

	case VerbString:
		name, spec, err := fieldFromArgs(s, action)
		if err != nil {
			return err
		}
		switch spec.Kind {
		case adminconfig.KindString, adminconfig.KindInt, adminconfig.KindDuration, adminconfig.KindByteSize:
		default:
			return errInvalidArg
		}
		current, err := c.currentFieldValue(ctx, scopeFromScreen(s), name)
		if err != nil {
			return err
		}
		s.orphanPickerKeyboard() // a new input abandons a live picker keyboard
		s.Pending = &Pending{
			ID:          s.NextPendingID(),
			Kind:        PendingStringInput,
			Field:       name,
			ScopeChatID: scopeFromScreen(s),
			ExpiresAt:   now.Add(PendingTTL),
		}
		fx.input = &InputRequest{
			PendingID:   s.Pending.ID,
			Text:        stringInputPrompt(spec, current),
			Placeholder: "New " + spec.Label,
		}

		return nil

	case VerbClear:
		scope := scopeFromScreen(s)
		if scope == 0 {
			return errInvalidArg
		}
		name, _, err := fieldFromArgs(s, action)
		if err != nil {
			return err
		}
		if err := c.service.ClearChatOverride(ctx, scope, name, adminID); err != nil {
			return err
		}
		s.setNotice(NoticeSuccess, "Using the global value.")
		s.MarkRerender()

		return nil

	case VerbPrompts:
		s.PushScreen(ScreenState{Kind: ScreenPrompts, ChatID: scopeFromScreen(s)})
		s.MarkRerender()

		return nil

	case VerbPromptFeat:
		feature, ok := featureFromArgs(action)
		if !ok {
			return errInvalidArg
		}
		s.PushScreen(ScreenState{Kind: ScreenPromptDetail, Feature: feature, ChatID: scopeFromScreen(s)})
		s.MarkRerender()

		return nil

	case VerbPromptView:
		feature, ok := featureFromArgs(action)
		if !ok {
			return errInvalidArg
		}
		body, _, err := c.activePrompt(ctx, feature, scopeFromScreen(s))
		if err != nil {
			return err
		}
		if body == "" && feature == decisionInstructions {
			s.setNotice(NoticeInfo, noticeNoInstructions)
			s.MarkRerender()

			return nil
		}
		if len(body) > PromptViewDocumentThreshold {
			fx.document = promptDocument(feature, body)
		} else {
			fx.message = &TextMessage{Text: body}
		}

		return nil

	case VerbPromptDL:
		feature, ok := featureFromArgs(action)
		if !ok {
			return errInvalidArg
		}
		body, _, err := c.activePrompt(ctx, feature, scopeFromScreen(s))
		if err != nil {
			return err
		}
		if body == "" && feature == decisionInstructions {
			s.setNotice(NoticeInfo, noticeNoInstructions)
			s.MarkRerender()

			return nil
		}
		fx.document = promptDocument(feature, body)

		return nil

	case VerbPromptBL:
		feature, ok := featureFromArgs(action)
		if !ok {
			return errInvalidArg
		}
		body, has := c.service.BuiltinPrompt(feature)
		if !has {
			s.setNotice(NoticeWarning, "No built-in template registered.")
			s.MarkRerender()

			return nil
		}
		fx.document = promptDocument(feature, body)

		return nil

	case VerbPromptText:
		feature, ok := featureFromArgs(action)
		if !ok {
			return errInvalidArg
		}
		s.orphanPickerKeyboard() // a new input abandons a live picker keyboard
		s.Pending = &Pending{
			ID:          s.NextPendingID(),
			Kind:        PendingPromptText,
			Feature:     feature,
			ScopeChatID: scopeFromScreen(s),
			ExpiresAt:   now.Add(PendingTTL),
		}
		fx.input = &InputRequest{PendingID: s.Pending.ID, Text: promptTextInputPrompt(feature, s.Screen.ChatID)}

		return nil

	case VerbPromptUp:
		feature, ok := featureFromArgs(action)
		if !ok {
			return errInvalidArg
		}
		s.orphanPickerKeyboard() // a new input abandons a live picker keyboard
		s.Pending = &Pending{
			ID:          s.NextPendingID(),
			Kind:        PendingDocumentUpload,
			Feature:     feature,
			ScopeChatID: scopeFromScreen(s),
			ExpiresAt:   now.Add(PendingTTL),
		}
		fx.input = &InputRequest{PendingID: s.Pending.ID, Text: promptUploadPrompt(feature, s.Screen.ChatID)}

		return nil

	case VerbPromptRstC:
		scope := scopeFromScreen(s)
		if scope == 0 {
			return errInvalidArg
		}
		feature, ok := featureFromArgs(action)
		if !ok {
			return errInvalidArg
		}
		description := fmt.Sprintf("Reset the chat template for %s?\n\nThe chat-scoped template will be deleted; the chat falls back to the global template.", promptFeatureLabel(feature))
		if feature == decisionInstructions {
			description = "Use the global decision instructions?\n\nThe chat's own instructions will be deleted."
		}
		s.PushScreen(confirmState(description, true, scope, feature))
		s.Confirm = &PendingConfirm{Kind: ConfirmChatPrompt, ChatID: scope, Feature: feature}
		s.MarkRerender()

		return nil

	case VerbPromptRstG:
		if scopeFromScreen(s) != 0 {
			return errInvalidArg
		}
		feature, ok := featureFromArgs(action)
		if !ok {
			return errInvalidArg
		}
		description := fmt.Sprintf("Restore the built-in %s template?\n\nThe stored global template will be deleted; every chat using it sees the built-in one.", promptFeatureLabel(feature))
		if feature == decisionInstructions {
			description = "Reset the global decision instructions to none?\n\nChats with their own instructions keep them."
		}
		s.PushScreen(confirmState(description, true, 0, feature))
		s.Confirm = &PendingConfirm{Kind: ConfirmGlobalPrompt, Feature: feature}
		s.MarkRerender()

		return nil

	case VerbAccess:
		page := 1
		if len(action.Args) == 1 {
			parsed, err := strconv.Atoi(action.Args[0])
			if err != nil || parsed < 1 {
				return errInvalidArg
			}
			page = parsed
		} else if len(action.Args) > 1 {
			return errInvalidArg
		}
		if s.Screen.Kind == ScreenAccess {
			s.Screen.Page = page
			s.Screen.Notice = ""
		} else {
			s.PushScreen(ScreenState{Kind: ScreenAccess, Page: page})
		}
		s.MarkRerender()

		return nil

	case VerbAllowAdd:
		if len(action.Args) != 1 {
			return errInvalidArg
		}
		chatID, err := strconv.ParseInt(action.Args[0], 10, 64)
		if err != nil {
			return errInvalidArg
		}
		if err := c.service.SetAllowlist(ctx, chatID, true, adminID); err != nil {
			return err
		}
		s.setNotice(NoticeSuccess, "Added to allowlist.")
		s.MarkRerender()

		return nil

	case VerbAllowRem:
		if len(action.Args) != 1 {
			return errInvalidArg
		}
		chatID, err := strconv.ParseInt(action.Args[0], 10, 64)
		if err != nil {
			return errInvalidArg
		}
		description := fmt.Sprintf("Remove chat %d from the allowlist?\n\nUnder the allowlist policy the chat will stop being served. The policy itself stays unchanged.", chatID)
		if entry, found := c.catalogEntry(ctx, chatID); found {
			description = fmt.Sprintf("Remove %s (%d) from the allowlist?\n\nUnder the allowlist policy the chat will stop being served. The policy itself stays unchanged.", truncateRunes(ChatEntryName(entry), 40), chatID)
		}
		s.PushScreen(confirmState(description, true, chatID, ""))
		s.Confirm = &PendingConfirm{Kind: ConfirmAllowlistDrop, ChatID: chatID}
		s.MarkRerender()

		return nil

	case VerbAccessPol:
		if len(action.Args) != 1 {
			return errInvalidArg
		}
		policy := adminconfig.AccessPolicy(action.Args[0])
		if !adminconfig.IsValidAccessPolicy(policy) {
			return errInvalidArg
		}
		current, err := c.service.AccessPolicy(ctx)
		if err != nil {
			return err
		}
		if policy == current {
			s.setNotice(NoticeInfo, "Policy "+string(policy)+" is already active.")
			s.MarkRerender()

			return nil
		}
		description, danger, err := c.policySwitchDescription(ctx, policy)
		if err != nil {
			return err
		}
		s.PushScreen(confirmState(description, danger, 0, ""))
		s.Confirm = &PendingConfirm{Kind: ConfirmPolicySwitch, Policy: policy}
		s.MarkRerender()

		return nil

	case VerbResetChat:
		return c.beginChatReset(ctx, s, false)

	case VerbResetAll:
		return c.beginChatReset(ctx, s, true)

	case VerbBack:
		previous := s.Screen
		s.PopScreen()
		s.Screen.Notice = ""
		// Field-by-field comparison: the screen state carries the model-picker
		// cache, which is volatile render input rather than screen identity
		// (and makes the struct incomparable). The pop-to-self case below is
		// the root screen; every other back press navigates.
		if s.Screen.Kind == previous.Kind && s.Screen.ChatID == previous.ChatID &&
			s.Screen.Page == previous.Page && s.Screen.Filter == previous.Filter &&
			s.Screen.Search == previous.Search && s.Screen.Field == previous.Field &&
			s.Screen.Feature == previous.Feature && s.Screen.Detail == previous.Detail &&
			s.Screen.Section == previous.Section &&
			s.Screen.Danger == previous.Danger && s.Screen.StickerSet == previous.StickerSet && previous.Notice == "" {
			return nil // byte-identical re-render: no API call, no seq bump
		}
		s.MarkRerender()

		return nil

	case VerbStickers, VerbStickerSet, VerbStickerExportNew, VerbStickerExportCur,
		VerbStickerImport, VerbStickerToggle, VerbStickerRemove, VerbStickerZipNew, VerbStickerZipCur:
		return c.handleStickerVerb(ctx, adminID, s, action, fx)

	case VerbConfirmYes:
		return c.executeConfirm(ctx, adminID, s)

	case VerbConfirmNo:
		if s.Confirm == nil {
			return nil
		}
		s.Confirm = nil
		s.PopScreen()
		s.setNotice(NoticeInfo, "Cancelled.")
		s.MarkRerender()

		return nil

	case VerbStats:
		if s.Screen.Kind == ScreenStatistics {
			return redraw(s)
		}
		s.PushScreen(ScreenState{Kind: ScreenStatistics})
		s.MarkRerender()

		return nil

	case VerbStatsExport:
		return c.handleStatsExport(s, fx)

	case VerbToolStats:
		if c.stats == nil {
			return errInvalidArg
		}
		switch s.Screen.Kind {
		case ScreenToolStats:
			return redraw(s)
		case ScreenStatistics:
			// The tool screen inherits the chat scope of the statistics screen.
			s.PushScreen(ScreenState{Kind: ScreenToolStats, ChatID: s.Screen.ChatID})
			s.MarkRerender()

			return nil
		default:
			return errInvalidArg
		}

	case VerbToolExport:
		return c.handleToolStatsExport(ctx, s, fx)

	case VerbStatsResetT:
		return c.beginStatsReset(s, ConfirmStatsTools,
			"Reset ALL tool usage statistics?\n\nThe reset is GLOBAL: advertisement, call, error, recovery and latency counters of every tool and chat restart (registered tools stay listed with zero counters). Turns that are in flight keep running; only completed turns after the reset are counted. General and interaction statistics are not touched. The saved copy in the database is replaced as well. This cannot be undone.")

	case VerbStatsProfile:
		if s.Screen.Kind != ScreenStatistics {
			return errInvalidArg
		}
		s.Screen.StatsProfile = cycleValue(statsProfileCycle, s.Screen.StatsProfile)
		s.Screen.Notice = ""
		s.MarkRerender()

		return nil

	case VerbStatsModel:
		if s.Screen.Kind != ScreenStatistics || c.stats == nil {
			return errInvalidArg
		}
		snap := c.stats.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{})
		cycle := append([]string{""}, observedDecisionModels(snap)...)
		s.Screen.StatsModel = cycleValue(cycle, s.Screen.StatsModel)
		s.Screen.Notice = ""
		s.MarkRerender()

		return nil

	case VerbStatsScope:
		if s.Screen.Kind == ScreenStatsScope {
			// Pagination within the open scope picker.
			page := 1
			if len(action.Args) == 1 {
				parsed, err := strconv.Atoi(action.Args[0])
				if err != nil || parsed < 1 {
					return errInvalidArg
				}
				page = parsed
			} else if len(action.Args) > 1 {
				return errInvalidArg
			}
			s.Screen.Page = page
			s.Screen.Notice = ""
			s.MarkRerender()

			return nil
		}
		if (s.Screen.Kind != ScreenStatistics && s.Screen.Kind != ScreenToolStats) || len(action.Args) != 0 {
			return errInvalidArg
		}
		s.PushScreen(ScreenState{Kind: ScreenStatsScope, ChatID: s.Screen.ChatID})
		s.MarkRerender()

		return nil

	case VerbStatsScopeSet:
		if s.Screen.Kind != ScreenStatsScope || len(action.Args) != 1 {
			return errInvalidArg
		}
		scope := int64(0)
		if action.Args[0] != "g" {
			parsed, err := strconv.ParseInt(action.Args[0], 10, 64)
			if err != nil {
				return errInvalidArg
			}
			scope = parsed
		}
		s.PopScreen()
		s.Screen.ChatID = scope
		s.Screen.Notice = ""
		s.MarkRerender()

		return nil

	case VerbStatsResetI:
		return c.beginStatsReset(s, ConfirmStatsInteraction,
			"Reset ALL interaction statistics?\n\nThe reset is GLOBAL: every chat's interaction observations — submissions, decisions, executions — are cleared, regardless of the filters on screen. In-flight operations keep running; only their statistics land in the fresh period. The saved copy in the database is replaced as well. This cannot be undone.")

	case VerbStatsResetG:
		return c.beginStatsReset(s, ConfirmStatsGeneral,
			"Reset general bot statistics?\n\nThe reset is GLOBAL: request counters, token totals and costs restart. Process uptime is not reset. This cannot be undone.")

	case VerbModelList:
		return c.handleModelList(ctx, s)

	case VerbModelPage:
		if s.Screen.Kind != ScreenFieldEditor || len(s.Screen.Models) == 0 || len(action.Args) != 1 {
			return errInvalidArg
		}
		page, err := strconv.Atoi(action.Args[0])
		if err != nil || page < 1 || page > modelPickerPages(s.Screen.Models) {
			return errInvalidArg
		}
		s.Screen.Page = page
		s.MarkRerender()

		return nil

	case VerbModelPick:
		return c.handleModelPick(ctx, adminID, s, action)

	case VerbProfilePick:
		return c.handleProfilePick(ctx, adminID, s, action, fx)

	case VerbListToggle, VerbListUp, VerbListDown:
		return c.handleListVerb(ctx, adminID, s, action)

	case VerbClearGlobal:
		name, spec, err := fieldFromArgs(s, action)
		if err != nil {
			return err
		}
		if scopeFromScreen(s) == 0 && canResetToDefault(spec) {
			if err := c.service.SetGlobalSetting(ctx, name, spec.Default, adminID); err != nil {
				return err
			}
			s.setNotice(NoticeSuccess, "Reset to the default.")
			s.MarkRerender()

			return nil
		}
		if scopeFromScreen(s) != 0 || !spec.Clearable || !isClearableModelField(name) {
			return errInvalidArg
		}
		if err := c.service.ClearGlobalSetting(ctx, name, adminID); err != nil {
			return err
		}
		switch name {
		case "systemone_model":
			s.setNotice(NoticeSuccess, "Global default model cleared — chats with explicit overrides keep theirs.")
		case "image_generation_model":
			s.setNotice(NoticeSuccess, "Image generation model cleared.")
		case "chat_model":
			s.setNotice(NoticeSuccess, "Cleared. The bot cannot reply until a chat model is selected.")
		default:
			s.setNotice(NoticeSuccess, "Cleared. The chat model is used instead.")
		}
		s.MarkRerender()

		return nil

	default:
		return errInvalidArg
	}
}

// handleModelList fetches and caches the backend model list of the field
// editor's picker. Discovery failures are a handled notice — manual entry
// remains available — never an error screen.
func (c *Controller) handleModelList(ctx context.Context, s *Session) error {
	if s.Screen.Kind != ScreenFieldEditor || s.Screen.ChatID != scopeFromScreen(s) {
		return errInvalidArg
	}
	discovery := c.discoveryFor(s.Screen.Field)
	if discovery == nil {
		s.setNotice(NoticeWarning, "No backend list available for this field — enter the model ID manually.")
		s.MarkRerender()

		return nil
	}

	models, err := discovery.ListModels(ctx)
	if err != nil {
		s.setNotice(NoticeWarning, "Backend model list is unavailable — enter the model ID manually.")
		s.MarkRerender()

		return nil //nolint:nilerr // the notice on the re-rendered editor is the handled outcome
	}
	if len(models) == 0 {
		s.setNotice(NoticeWarning, "The backend lists no suitable models — enter the model ID manually.")
		s.MarkRerender()

		return nil
	}

	sort.Strings(models)
	// Reordering happens before caching: picks carry an index into this list.
	if s.Screen.Field == systemOneModelField {
		models = orderSystemOneModels(models)
	}
	s.Screen.Models = models
	s.Screen.Page = 1
	s.Screen.Notice = ""
	s.MarkRerender()

	return nil
}

// handleModelPick applies the cached list entry at the pressed index. The
// cache stays: admins often compare models by picking one after another.
func (c *Controller) handleModelPick(ctx context.Context, adminID int64, s *Session, action Action) error {
	if s.Screen.Kind != ScreenFieldEditor || len(action.Args) != 2 || len(s.Screen.Models) == 0 {
		return errInvalidArg
	}

	scope := scopeFromScreen(s)
	name, ok := FieldName(action.Args[0], scope == 0)
	if !ok || name != s.Screen.Field {
		return errInvalidArg
	}
	index, err := strconv.Atoi(action.Args[1])
	if err != nil || index < 0 || index >= len(s.Screen.Models) {
		return errInvalidArg
	}

	model := s.Screen.Models[index]
	if scope == 0 {
		err = c.service.SetGlobalSetting(ctx, name, model, adminID)
	} else {
		err = c.service.SetChatSetting(ctx, scope, name, model, adminID)
	}
	if err != nil {
		return err
	}

	s.setNotice(NoticeSuccess, "Saved.")
	s.MarkRerender()

	return nil
}

func (c *Controller) handleCatalogVerb(_ context.Context, s *Session, action Action, fx *fx, now time.Time) error {
	arg := ""
	if len(action.Args) > 0 {
		arg = action.Args[0]
	}

	switch arg {
	case "s":
		s.orphanPickerKeyboard() // a new input abandons a live picker keyboard
		s.Pending = &Pending{ID: s.NextPendingID(), Kind: PendingSearchInput, ExpiresAt: now.Add(PendingTTL)}
		fx.input = &InputRequest{
			PendingID:   s.Pending.ID,
			Text:        searchInputPrompt(),
			Placeholder: "Search query",
		}

		return nil

	case "a":
		requestID := randomRequestID()
		// No orphan on purpose: a NEW picker supersedes the reply keyboard in
		// place (the fresh keyboard send replaces the old one on the client).
		s.Pending = &Pending{
			ID:        s.NextPendingID(),
			Kind:      PendingChatPicker,
			RequestID: requestID,
			ExpiresAt: now.Add(PendingTTL),
		}
		fx.picker = &PickerRequest{PendingID: s.Pending.ID, RequestID: requestID, Text: pickerPromptText()}

		return nil

	default:
		if filter, ok := parseCatalogFilter(arg); ok {
			if s.Screen.Kind == ScreenCatalog {
				s.Screen.Filter = filter
				s.Screen.Page = 1
				s.Screen.Notice = ""
			} else {
				s.PushScreen(ScreenState{Kind: ScreenCatalog, Filter: filter, Page: 1})
			}
			s.MarkRerender()

			return nil
		}

		page, err := strconv.Atoi(arg)
		if err != nil || page < 1 {
			return errInvalidArg
		}
		if s.Screen.Kind == ScreenCatalog {
			s.Screen.Page = page
			s.Screen.Notice = ""
		} else {
			s.PushScreen(ScreenState{Kind: ScreenCatalog, Page: page})
		}
		s.MarkRerender()

		return nil
	}
}

func (c *Controller) handleValueVerb(ctx context.Context, adminID int64, s *Session, action Action) error {
	if len(action.Args) != 2 {
		return errInvalidArg
	}

	scope := scopeFromScreen(s)
	name, spec, err := fieldFromArgs(s, action)
	if err != nil {
		return err
	}

	clearOverride := false
	value := action.Args[1]
	switch spec.Kind {
	case adminconfig.KindEnum:
		// validated inside the service Set operation
		if reason, unavailable := c.opts.Deployment.UnavailableReason(name, value); unavailable {
			s.setNotice(NoticeWarning, spec.EnumLabel(value)+" is unavailable: "+reason)
			s.MarkRerender()

			return nil
		}
	case adminconfig.KindInt, adminconfig.KindDuration, adminconfig.KindByteSize:
		// presets, validated inside the service Set operation
	case adminconfig.KindBool:
		switch value {
		case "on":
			value = "true"
		case "off":
			value = "false"
		default:
			return errInvalidArg
		}
	case adminconfig.KindBoolTriState:
		switch value {
		case "on":
			value = "true"
		case "off":
			value = "false"
		case "inh":
			clearOverride = true
		default:
			return errInvalidArg
		}
	default:
		return errInvalidArg
	}

	// Enabling any interactive profile as the GLOBAL default routes through
	// a scope confirmation: every chat inheriting the default starts
	// participating proactively. Returning to non_interactive and per-chat
	// overrides apply directly.
	if scope == 0 && name == "default_interaction_profile" && c.profileEnablesParticipation(adminconfig.InteractionProfile(value)) {
		return c.beginGlobalProfileConfirmation(ctx, s, adminconfig.InteractionProfile(value))
	}

	switch {
	case scope == 0:
		err = c.service.SetGlobalSetting(ctx, name, value, adminID)
	case clearOverride:
		err = c.service.ClearChatOverride(ctx, scope, name, adminID)
	default:
		err = c.service.SetChatSetting(ctx, scope, name, value, adminID)
	}
	if err != nil {
		return err
	}

	s.setNotice(NoticeSuccess, "Saved.")
	s.MarkRerender()

	return nil
}

// handleListVerb adds, removes or moves one entry of an ordered list field.
// Unavailable entries cannot be added, and the list keeps MinItems entries.
func (c *Controller) handleListVerb(ctx context.Context, adminID int64, s *Session, action Action) error {
	if len(action.Args) != 2 || s.Screen.Kind != ScreenFieldEditor {
		return errInvalidArg
	}
	scope := scopeFromScreen(s)
	name, spec, err := fieldFromArgs(s, action)
	if err != nil || spec.Kind != adminconfig.KindList {
		return errInvalidArg
	}
	entry := action.Args[1]
	if !slices.ContainsFunc(spec.Enum, func(o adminconfig.EnumOption) bool { return o.Value == entry }) {
		return errInvalidArg
	}
	current, err := c.currentFieldValue(ctx, scope, name)
	if err != nil {
		return err
	}

	list := splitList(current)
	index := slices.Index(list, entry)
	switch action.Verb {
	case VerbListToggle:
		switch {
		case index >= 0 && len(list) <= spec.MinItems:
			s.setNotice(NoticeWarning, fmt.Sprintf("%s: keep at least %d — add another entry first.", spec.Label, spec.MinItems))
			s.MarkRerender()

			return nil
		case index >= 0:
			list = slices.Delete(list, index, index+1)
		default:
			if reason, unavailable := c.opts.Deployment.UnavailableReason(name, entry); unavailable {
				s.setNotice(NoticeWarning, spec.EnumLabel(entry)+" is unavailable: "+reason)
				s.MarkRerender()

				return nil
			}
			list = append(list, entry)
		}
	case VerbListUp:
		if index <= 0 {
			return clearNotice(s)
		}
		list[index-1], list[index] = list[index], list[index-1]
	case VerbListDown:
		if index < 0 || index == len(list)-1 {
			return clearNotice(s)
		}
		list[index], list[index+1] = list[index+1], list[index]
	}

	value := strings.Join(list, ",")
	if scope == 0 {
		err = c.service.SetGlobalSetting(ctx, name, value, adminID)
	} else {
		err = c.service.SetChatSetting(ctx, scope, name, value, adminID)
	}
	if err != nil {
		return err
	}
	s.setNotice(NoticeSuccess, "Saved.")
	s.MarkRerender()

	return nil
}

// beginGlobalProfileConfirmation builds the scope confirmation for enabling
// an interactive profile as the global default. The description names the
// inheriting-chat count so the operator sees the blast radius before
// confirming.
func (c *Controller) beginGlobalProfileConfirmation(ctx context.Context, s *Session, profile adminconfig.InteractionProfile) error {
	count, err := c.service.CountChatsInheritingProfile(ctx)
	if err != nil {
		return err
	}

	description := fmt.Sprintf(
		"Set %s as the global default interaction profile?\n\n%d chat(s) currently inherit the global profile and will participate proactively in ordinary conversations. Chats with their own profile override are unaffected.",
		adminconfig.InteractionProfileLabel(profile), count)
	s.PushScreen(confirmState(description, false, 0, ""))
	s.Confirm = &PendingConfirm{Kind: ConfirmGlobalProfile, Profile: profile}
	s.MarkRerender()

	return nil
}

func (c *Controller) executeConfirm(ctx context.Context, adminID int64, s *Session) error {
	confirm := s.Confirm
	if confirm == nil {
		s.setNotice(NoticeInfo, "Nothing to confirm.")
		s.MarkRerender()

		return nil
	}

	var notice string
	kind := NoticeSuccess
	var afterPop func()
	switch confirm.Kind {
	case ConfirmStickerRemove:
		if c.opts.Stickers == nil {
			return errInvalidArg
		}
		if err := c.opts.Stickers.RemoveSet(ctx, confirm.StickerSet, adminID); err != nil {
			return errors.New(stickerFailureText(err))
		}
		notice = "Sticker set " + confirm.StickerSet + " removed."
		afterPop = func() {
			// Pop the card of the removed set too, then re-snapshot the list.
			s.PopScreen()
			c.refreshStickerSets(s)
		}
	case ConfirmPolicySwitch:
		if err := c.service.SetAccessPolicy(ctx, confirm.Policy, adminID); err != nil {
			return err
		}
		notice = "Policy switched to " + string(confirm.Policy) + "."
	case ConfirmAllowlistDrop:
		if err := c.service.SetAllowlist(ctx, confirm.ChatID, false, adminID); err != nil {
			return err
		}
		notice = "Removed from allowlist."
	case ConfirmChatSettings:
		if err := c.service.ClearChatSettingsKeepingInstructions(ctx, confirm.ChatID, adminID); err != nil {
			return err
		}
		notice = "Setting overrides cleared — using global values. Prompts kept."
	case ConfirmChatEverything:
		var err error
		kind, notice, err = c.resetChatEverything(ctx, confirm.ChatID, adminID)
		if err != nil {
			return err
		}
	case ConfirmChatPrompt:
		if confirm.Feature == decisionInstructions {
			if err := c.service.ClearChatOverride(ctx, confirm.ChatID, string(decisionInstructions), adminID); err != nil {
				return err
			}
			notice = "Chat instructions removed — using the global ones."

			break
		}
		if err := c.service.ResetChatPrompt(ctx, confirm.Feature, confirm.ChatID, adminID); err != nil {
			return err
		}
		notice = "Chat template removed — using the global template."
	case ConfirmGlobalPrompt:
		if confirm.Feature == decisionInstructions {
			if err := c.service.ClearGlobalSetting(ctx, string(decisionInstructions), adminID); err != nil {
				return err
			}
			notice = "Decision instructions cleared."

			break
		}
		if err := c.service.RestoreBuiltinGlobalPrompt(ctx, confirm.Feature, adminID); err != nil {
			return err
		}
		notice = "Built-in template restored."
	case ConfirmGlobalProfile:
		// The profile was valid when the confirmation was built; a custom
		// one may have been deleted since (in the web admin).
		// A profile made inert since (both actions turned off in the web
		// admin) is applied all the same: an inert default is harmless.
		_, found := c.lookupProfile(confirm.Profile)
		if found {
			err := c.service.SetGlobalSetting(ctx, "default_interaction_profile", string(confirm.Profile), adminID)
			if errors.Is(err, adminconfig.ErrProfileNotFound) {
				// Deleted between the catalog check and the write.
				found = false
			} else if err != nil {
				return err
			}
		}
		if !found {
			kind, notice = NoticeWarning, msgProfileGone
			afterPop = func() { c.refreshProfilePicker(s) }

			break
		}
		notice = "Default interaction profile set to " + adminconfig.InteractionProfileLabel(confirm.Profile) + "."
	case ConfirmStatsInteraction:
		if c.stats == nil {
			return errInvalidArg
		}
		generation := c.stats.ResetInteraction()
		c.recordStatsReset(ctx, adminID, "interaction")
		kind, notice = c.resetNotice(ctx, statistics.InteractionDatasetName, generation,
			"Interaction statistics reset — the observation period restarted.")
	case ConfirmStatsTools:
		if c.stats == nil {
			return errInvalidArg
		}
		generation := c.stats.ResetToolUsage()
		c.recordStatsReset(ctx, adminID, "tools")
		kind, notice = c.resetNotice(ctx, statistics.ToolDatasetName, generation,
			"Tool statistics reset — the observation period restarted.")
	case ConfirmStatsGeneral:
		if c.stats == nil {
			return errInvalidArg
		}
		c.stats.ResetGeneral()
		c.recordStatsReset(ctx, adminID, "general")
		notice = "General statistics reset — process uptime kept."
	default:
		return errInvalidArg
	}

	s.Confirm = nil
	s.PopScreen()
	if afterPop != nil {
		afterPop()
	}
	s.setNotice(kind, notice)
	s.MarkRerender()

	return nil
}

// processReply runs inside the session lock: it matches the reply against
// the live pending input and either processes it or fails closed.
func (c *Controller) processReply(ctx context.Context, adminID int64, s *Session, in ReplyInput, fx *fx) error {
	now := c.manager.Now()
	p := s.Pending

	if p == nil || p.PromptMsgID == 0 || p.PromptMsgID != in.ReplyToMsgID {
		if p != nil && p.Expired(now) {
			s.dropPending()
		}
		fx.message = unmatchedFeedback(in)

		return nil
	}

	if p.Expired(now) {
		s.dropPending()
		s.setNotice(NoticeWarning, "Input request expired.")
		s.MarkRerender()
		fx.message = &TextMessage{Text: msgInputInactive}

		return nil
	}

	// The matched prompt message stays correlated until the outcome is
	// known: when persistence fails, the pending must keep matching its
	// original prompt so the admin can simply reply again. invalid()
	// releases the ID so its fresh retry prompt can re-arm the SAME
	// pending; success paths clear the pending outright.
	promptMsgID := p.PromptMsgID

	deletePromptAndReply := func() {
		fx.deletes = append(fx.deletes, promptMsgID, in.ReplyMsgID)
	}

	// invalid records the failed attempt, cleans up, and either requests a
	// fresh prompt or cancels after MaxInputAttempts tries.
	invalid := func(err error) error {
		p.Attempts++
		p.PromptMsgID = 0 // released: the fresh retry prompt re-arms this pending
		deletePromptAndReply()

		if p.Attempts >= MaxInputAttempts {
			s.dropPending()
			s.setNotice(NoticeWarning, "Input cancelled after too many invalid attempts.")
			s.MarkRerender()
			fx.message = &TextMessage{Text: fmt.Sprintf("Input cancelled after %d invalid attempts: %v", MaxInputAttempts, err)}

			return nil
		}

		p.ExpiresAt = now.Add(PendingTTL)
		text, placeholder := c.retryPrompt(ctx, p, err)
		fx.input = &InputRequest{PendingID: p.ID, Text: text, Placeholder: placeholder}

		return nil
	}

	textOnly := func() (string, error) {
		if in.Document != nil {
			return "", errors.New("send a text message, not a document")
		}

		return strings.TrimSpace(in.Text), nil
	}

	switch p.Kind {
	case PendingStringInput:
		if strings.TrimSpace(in.Text) == "" && in.Document == nil {
			return invalid(errors.New("the value must not be empty"))
		}
		text, err := textOnly()
		if err != nil {
			return invalid(err)
		}
		spec, err := fieldSpecFor(p.Field, p.ScopeChatID)
		if err != nil {
			return err
		}
		value, err := spec.ParseAndValidate(text)
		if err != nil {
			return invalid(err)
		}
		if p.ScopeChatID == 0 {
			err = c.service.SetGlobalSetting(ctx, p.Field, value, adminID)
		} else {
			err = c.service.SetChatSetting(ctx, p.ScopeChatID, p.Field, value, adminID)
		}
		if err != nil {
			return err
		}
		s.dropPending()
		s.setNotice(NoticeSuccess, "Saved.")
		s.MarkRerender()
		deletePromptAndReply()

		return nil

	case PendingSearchInput:
		text, err := textOnly()
		if err != nil {
			return invalid(err)
		}
		if text == "" {
			return invalid(errors.New("the search query must not be empty; send - to clear"))
		}
		if text == "-" {
			text = ""
		}
		s.dropPending()
		deletePromptAndReply()
		if s.Screen.Kind == ScreenCatalog {
			s.Screen.Search = text
			s.Screen.Page = 1
			s.Screen.Notice = ""
		} else {
			s.PushScreen(ScreenState{Kind: ScreenCatalog, Search: text})
		}
		s.MarkRerender()

		return nil

	case PendingPromptText:
		if in.Document != nil {
			return invalid(errors.New("send a text message, not a document"))
		}
		// Prompt bodies are stored verbatim: trimming is validation only
		// (whitespace-only means empty — the service rejects it below).
		if strings.TrimSpace(in.Text) == "" {
			return invalid(errors.New("the text must not be empty"))
		}
		body := string(promptContent(p.Feature, []byte(in.Text)))
		if limit := promptBodyLimit(p.Feature); len(body) > limit {
			return invalid(fmt.Errorf("the text exceeds %d bytes", limit))
		}
		if err := c.validatePrompt(p.Feature, body); err != nil {
			return invalid(err)
		}
		if err := c.setPrompt(ctx, p.Feature, p.ScopeChatID, body, adminID); err != nil {
			return err
		}
		s.dropPending()
		s.setNotice(NoticeSuccess, promptSavedNotice(p.Feature))
		s.MarkRerender()
		deletePromptAndReply()

		return nil

	case PendingDocumentUpload:
		doc := in.Document
		var content []byte
		if doc != nil {
			content = promptContent(p.Feature, doc.Content)
		}
		switch {
		case doc == nil:
			return invalid(errors.New("reply with a .txt or .md document"))
		case !hasPromptFileExtension(doc.Filename):
			return invalid(errors.New("only .txt and .md files are accepted"))
		case doc.Oversized || len(content) > promptBodyLimit(p.Feature):
			return invalid(fmt.Errorf("the document exceeds %d bytes", promptBodyLimit(p.Feature)))
		case !utf8.Valid(doc.Content):
			return invalid(errors.New("the document must be UTF-8 text"))
		}
		if err := c.validatePrompt(p.Feature, string(content)); err != nil {
			return invalid(err)
		}
		if err := c.setPrompt(ctx, p.Feature, p.ScopeChatID, string(content), adminID); err != nil {
			return err
		}
		s.dropPending()
		s.setNotice(NoticeSuccess, promptSavedNotice(p.Feature))
		s.MarkRerender()
		deletePromptAndReply()

		return nil

	case PendingStickerSetRef, PendingStickerDocument:
		notice, document, err := c.processStickerReply(ctx, adminID, p, in)
		if err != nil {
			return invalid(err)
		}
		s.dropPending()
		c.refreshStickerSets(s)
		s.setNotice(NoticeSuccess, notice)
		s.MarkRerender()
		deletePromptAndReply()
		fx.document = document

		return nil

	case PendingStickerZipRef:
		if c.opts.Stickers == nil {
			return invalid(errors.New("the sticker catalog is not available"))
		}
		if in.Document != nil {
			return invalid(errors.New("send the sticker set name or link as text"))
		}
		name, err := stickers.ParseSetReference(strings.TrimSpace(in.Text))
		if err != nil {
			return invalid(errors.New(stickerFailureText(err)))
		}
		s.dropPending()
		c.refreshStickerSets(s)
		s.setNotice(NoticeInfo, stickerArchivePreparingNotice(name))
		s.MarkRerender()
		deletePromptAndReply()
		fx.archive = &StickerArchiveJob{Set: name}

		return nil

	case PendingChatPicker:
		// The picker helper message also accepts a numeric reply as the
		// manual chat-ID fallback. The reply keyboard dies with the selection.
		if in.Document != nil {
			return invalid(errors.New("select a chat with the keyboard button, or reply with a numeric chat ID"))
		}
		chatID, err := strconv.ParseInt(strings.TrimSpace(in.Text), 10, 64)
		if err != nil {
			return invalid(errors.New("select a chat with the keyboard button, or reply with a numeric chat ID"))
		}
		s.orphanPickerKeyboard()
		beginChatCompletion(p, chatID)
		deletePromptAndReply()
		fx.verify = &VerifyChat{ChatID: chatID}

		return nil

	default:
		fx.message = unmatchedFeedback(in)

		return nil
	}
}

// beginChatCompletion moves a pending input into the "awaiting GetChat
// completion" state shared by the picker button and a typed chat ID: no further
// replies or chat_shared events match it, CompleteChatAdd expects exactly
// this state.
func beginChatCompletion(p *Pending, chatID int64) {
	p.Kind = PendingChatPicker
	p.RequestID = 0
	p.ScopeChatID = chatID
	p.PromptMsgID = 0
}

func (c *Controller) retryPrompt(ctx context.Context, p *Pending, warning error) (string, string) {
	var text, placeholder string
	switch p.Kind {
	case PendingStringInput:
		if spec, err := fieldSpecFor(p.Field, p.ScopeChatID); err == nil {
			current, _ := c.currentFieldValue(ctx, p.ScopeChatID, p.Field)
			text = stringInputPrompt(spec, current)
			placeholder = "New " + spec.Label
		}
	case PendingSearchInput:
		text, placeholder = searchInputPrompt(), "Search query"
	case PendingPromptText:
		text = promptTextInputPrompt(p.Feature, p.ScopeChatID)
	case PendingDocumentUpload:
		text = promptUploadPrompt(p.Feature, p.ScopeChatID)
	case PendingStickerSetRef:
		text, placeholder = stickerSetRefPrompt(), "Sticker set name or link"
	case PendingStickerDocument:
		text = stickerUploadPrompt()
	case PendingStickerZipRef:
		text, placeholder = stickerZipRefPrompt(), "Sticker set name or link"
	case PendingChatPicker:
		text = pickerPromptText()
	}

	return fmt.Sprintf("%s\n\n⚠️ %v\n\nTry again (attempt %d of %d).", text, warning, p.Attempts, MaxInputAttempts), placeholder
}

// buildScreen builds the presentation screen for a screen state from fresh
// store queries. It runs after the commit; the render gate guarantees the
// newest committed state is what ends up visible.
func (c *Controller) buildScreen(ctx context.Context, seq uint32, state ScreenState) (*Screen, error) {
	b := screenBuilder{seq: seq}

	var screen *Screen
	switch state.Kind {
	case ScreenDashboard:
		summary, err := c.service.AccessSummary(ctx)
		if err != nil {
			return nil, err
		}
		recent, err := c.service.RecentChats(ctx, 3, c.adminIDs)
		if err != nil {
			return nil, err
		}
		global, err := c.service.Store().GetGlobalSettings(ctx)
		if err != nil {
			return nil, err
		}
		warnings := adminconfig.GlobalWarningFlagsFor(global)
		screen = b.dashboard(DashboardData{
			Summary:            summary,
			RecentChats:        recent,
			Uptime:             c.manager.Now().Sub(c.started),
			Stickers:           c.opts.Stickers != nil,
			PrivacyModeBlocked: c.opts.PrivacyModeBlocks != nil && c.opts.PrivacyModeBlocks(ctx),
			DebugLogging:       warnings.DebugLogging,
			NoChatModel:        warnings.NoChatModel,
		})

	case ScreenCatalog:
		page, err := c.service.QueryChats(ctx, adminconfig.ChatQuery{Filter: state.Filter, Search: state.Search, Page: state.Page})
		if err != nil {
			return nil, err
		}
		screen = b.catalog(CatalogData{Page: page, Filter: state.Filter, Search: state.Search})

	case ScreenHub:
		data, err := c.hubData(ctx, state.ChatID)
		if err != nil {
			return nil, err
		}
		screen = b.hub(data)

	case ScreenSection:
		data, err := c.sectionData(ctx, state)
		if err != nil {
			return nil, err
		}
		screen = b.section(data)

	case ScreenFieldEditor:
		data, err := c.fieldEditorData(ctx, state)
		if err != nil {
			return nil, err
		}
		screen = b.fieldEditor(data)

	case ScreenPrompts:
		overview, err := c.promptOverview(ctx, state.ChatID)
		if err != nil {
			return nil, err
		}
		screen = b.promptsMenu(PromptsMenuData{
			ChatScope: state.ChatID,
			ChatName:  c.chatDisplayName(ctx, state.ChatID),
			Overview:  overview,
		})

	case ScreenPromptDetail:
		body, source, err := c.activePrompt(ctx, state.Feature, state.ChatID)
		if err != nil {
			return nil, err
		}
		overview, err := c.promptOverview(ctx, state.ChatID)
		if err != nil {
			return nil, err
		}
		status := adminconfig.PromptStatus{Feature: state.Feature}
		for _, entry := range overview {
			if entry.Feature == state.Feature {
				status = entry
			}
		}
		builtin, hasBuiltin := c.service.BuiltinPrompt(state.Feature)
		screen = b.promptDetail(PromptDetailData{
			Feature:      state.Feature,
			ChatScope:    state.ChatID,
			ChatName:     c.chatDisplayName(ctx, state.ChatID),
			Status:       status,
			ActiveBody:   body,
			ActiveSource: source,
			BuiltinBody:  builtin,
			HasBuiltin:   hasBuiltin,
		})

	case ScreenAccess:
		summary, err := c.service.AccessSummary(ctx)
		if err != nil {
			return nil, err
		}
		entries, err := c.service.Allowlist(ctx)
		if err != nil {
			return nil, err
		}
		page := state.Page
		if page < 1 {
			page = 1
		}
		// The allowlist is unbounded; paginate like the catalog so the
		// screen always fits Telegram's message and keyboard limits.
		pages := (len(entries) + adminconfig.DefaultChatPageSize - 1) / adminconfig.DefaultChatPageSize
		if pages > 0 && page > pages {
			page = pages
		}
		start := (page - 1) * adminconfig.DefaultChatPageSize
		end := start + adminconfig.DefaultChatPageSize
		if end > len(entries) {
			end = len(entries)
		}
		screen = b.access(AccessData{
			Summary: summary,
			Entries: entries[start:end],
			Total:   len(entries),
			Page:    page,
			Pages:   pages,
		})

	case ScreenStatistics:
		data := StatisticsData{General: "Statistics are not available."}
		if c.stats != nil {
			if c.opts.LiveStatus != nil {
				data.General = statistics.StatusJSON(c.stats.GeneralSnapshot(), c.opts.LiveStatus(ctx))
			} else {
				data.General = statistics.GeneralJSON(c.stats.GeneralSnapshot())
			}
			chatName := ""
			if state.ChatID != 0 {
				chatName = fmt.Sprintf("%s (%d)", truncateRunes(c.chatDisplayName(ctx, state.ChatID), 32), state.ChatID)
			}
			data.Interaction = c.interactionStatsData(state, chatName)
		}
		screen = b.statistics(data)

	case ScreenToolStats:
		data := ToolStatsData{}
		if c.stats != nil {
			data.View = c.toolStatsData(ctx, state)
		}
		screen = b.toolStats(data)

	case ScreenStatsScope:
		chats, err := c.service.ChatList(ctx)
		if err != nil {
			return nil, err
		}
		page := state.Page
		if page < 1 {
			page = 1
		}
		pages := (len(chats) + statsScopePageSize - 1) / statsScopePageSize
		if pages > 0 && page > pages {
			page = pages
		}
		start := (page - 1) * statsScopePageSize
		end := start + statsScopePageSize
		if end > len(chats) {
			end = len(chats)
		}
		screen = b.statsScope(StatsScopeData{
			Chats:   chats[start:end],
			Current: state.ChatID,
			Total:   len(chats),
			Page:    page,
			Pages:   pages,
		})

	case ScreenStickers:
		if c.opts.Stickers == nil {
			return nil, errors.New("sticker catalog is not available")
		}
		screen = b.stickers(c.stickersData(state))

	case ScreenStickerSet:
		if c.opts.Stickers == nil {
			return nil, errors.New("sticker catalog is not available")
		}
		screen = b.stickerSet(c.stickerSetData(state))

	case ScreenConfirm:
		screen = b.confirm(ConfirmData{Description: state.Detail, Danger: state.Danger})

	default:
		return nil, fmt.Errorf("unknown screen kind %q", state.Kind)
	}

	if state.Notice != "" {
		screen.Text = state.NoticeKind.mark() + state.Notice + "\n\n" + screen.Text
	}

	return screen, nil
}

func (c *Controller) currentFieldValue(ctx context.Context, scopeChatID int64, field string) (string, error) {
	spec, err := fieldSpecFor(field, scopeChatID)
	if err != nil {
		return "", err
	}

	if scopeChatID == 0 {
		settings, err := c.service.Store().GetGlobalSettings(ctx)
		if err != nil {
			return "", err
		}

		return globalSettingsValue(settings, spec), nil
	}

	view, err := c.service.EffectiveChatConfig(ctx, scopeChatID)
	if err != nil {
		return "", err
	}
	for _, entry := range view.Fields {
		if entry.Spec.Name == field {
			return entry.Effective, nil
		}
	}

	return "", nil
}

func (c *Controller) catalogEntry(ctx context.Context, chatID int64) (adminconfig.ChatCatalogEntry, bool) {
	chats, err := c.service.ChatList(ctx)
	if err != nil {
		return adminconfig.ChatCatalogEntry{}, false
	}
	for _, chat := range chats {
		if chat.ChatID == chatID {
			return chat, true
		}
	}

	return adminconfig.ChatCatalogEntry{}, false
}

func (c *Controller) chatDisplayName(ctx context.Context, chatID int64) string {
	if entry, found := c.catalogEntry(ctx, chatID); found {
		return ChatEntryName(entry)
	}

	return strconv.FormatInt(chatID, 10)
}

func (c *Controller) policySwitchDescription(ctx context.Context, policy adminconfig.AccessPolicy) (string, bool, error) {
	if policy == adminconfig.AccessPolicyAllowAll {
		return "Switch the access policy to allow_all?\n\n" +
			"EVERY chat will be able to use the bot. Allowlist membership is kept but not enforced. " +
			"Reminders will deliver to all chats again.", true, nil
	}

	summary, err := c.service.AccessSummary(ctx)
	if err != nil {
		return "", false, err
	}

	description := "Switch the access policy to allowlist?\n\n" +
		"Only allowlisted chats and admin DMs will be served. Reminders to other chats stop delivering."
	if summary.AllowlistCount == 0 {
		description += "\n\n⚠️ The allowlist is EMPTY: all ordinary chats will be denied."
	}

	return description, false, nil
}

func confirmState(description string, danger bool, chatID int64, feature adminconfig.PromptFeature) ScreenState {
	return ScreenState{Kind: ScreenConfirm, ChatID: chatID, Feature: feature, Detail: description, Danger: danger}
}

// clearNotice re-renders only when there is a notice to drop; an unchanged
// screen costs no API call and no sequence bump.
func clearNotice(s *Session) error {
	if s.Screen.Notice == "" {
		return nil
	}

	return redraw(s)
}

// redraw refreshes the current screen from fresh data. It always re-renders:
// the data may have changed since the last render (statistics counters), and
// the bumped sequence keeps Telegram from rejecting the edit as unchanged.
func redraw(s *Session) error {
	s.Screen.Notice = ""
	s.MarkRerender()

	return nil
}

// scopeFromScreen reports the chat scope (0 = global) the pressed button
// belongs to, derived from the screen it was rendered on.
func scopeFromScreen(s *Session) int64 {
	switch s.Screen.Kind {
	case ScreenHub, ScreenSection, ScreenFieldEditor, ScreenPrompts, ScreenPromptDetail:
		return s.Screen.ChatID
	default:
		return 0
	}
}

func fieldFromArgs(s *Session, action Action) (string, adminconfig.FieldSpec, error) {
	if len(action.Args) < 1 {
		return "", adminconfig.FieldSpec{}, errInvalidArg
	}

	scope := scopeFromScreen(s)
	name, ok := FieldName(action.Args[0], scope == 0)
	if !ok {
		return "", adminconfig.FieldSpec{}, errInvalidArg
	}

	spec, err := fieldSpecFor(name, scope)
	if err != nil {
		return "", adminconfig.FieldSpec{}, errInvalidArg
	}

	return name, spec, nil
}

func featureFromArgs(action Action) (adminconfig.PromptFeature, bool) {
	if len(action.Args) != 1 {
		return "", false
	}

	feature, ok := PromptFeatureFromCode(action.Args[0])

	return feature, ok
}

func fieldSpecFor(name string, scopeChatID int64) (adminconfig.FieldSpec, error) {
	specs := adminconfig.ChatFieldSpecs()
	if scopeChatID == 0 {
		specs = adminconfig.GlobalFieldSpecs()
	}
	for _, spec := range specs {
		if spec.Name == name {
			return spec, nil
		}
	}

	return adminconfig.FieldSpec{}, fmt.Errorf("unknown settings field %q", name)
}

func parseCatalogFilter(arg string) (adminconfig.ChatFilter, bool) {
	switch arg {
	case string(adminconfig.ChatFilterAll):
		return adminconfig.ChatFilterAll, true
	case string(adminconfig.ChatFilterGroups), "gr":
		return adminconfig.ChatFilterGroups, true
	case string(adminconfig.ChatFilterPrivate), "pr":
		return adminconfig.ChatFilterPrivate, true
	default:
		return adminconfig.ChatFilterAll, false
	}
}

func accessStatusLabel(policy adminconfig.AccessPolicy, allowlisted bool) string {
	switch {
	case policy == adminconfig.AccessPolicyAllowlist && allowlisted:
		return "allowlisted"
	case policy == adminconfig.AccessPolicyAllowlist:
		return "blocked (allowlist policy)"
	case allowlisted:
		return "allowlisted (policy already allows all)"
	default:
		return "allowed via allow_all (not allowlisted)"
	}
}

func promptDocument(feature adminconfig.PromptFeature, body string) *DocumentPayload {
	filename := string(feature) + "_template.txt"
	if feature == decisionInstructions {
		filename = string(feature) + ".txt"
	}

	return &DocumentPayload{Filename: filename, Content: []byte(body)}
}

// --- statistics screen helpers (#161) ---

// statsScopePageSize bounds one page of the statistics scope picker; the
// catalog itself is unbounded.
const statsScopePageSize = adminconfig.DefaultChatPageSize

// statsScopeOf maps the statistics screen state to the snapshot scope:
// ChatID 0 is the global scope.
func statsScopeOf(state ScreenState) statistics.InteractionScope {
	if state.ChatID == 0 {
		return statistics.GlobalScope()
	}

	return statistics.ChatScope(state.ChatID)
}

// statsFiltersOf maps the statistics screen state to the snapshot filters.
func statsFiltersOf(state ScreenState) statistics.InteractionFilters {
	return statistics.InteractionFilters{Profile: state.StatsProfile, DecisionModel: state.StatsModel}
}

// statsProfileCycle is the profile-filter cycle: All first, then the
// supported profiles in their declared order.
var statsProfileCycle = func() []string {
	values := []string{""}
	for _, profile := range adminconfig.InteractionProfiles() {
		values = append(values, string(profile))
	}

	return values
}()

// cycleValue advances one step through a filter cycle, wrapping around.
// A current value missing from the cycle (vanished from observations after
// a reset) falls back to the first entry (All).
func cycleValue(cycle []string, current string) string {
	for i, value := range cycle {
		if value == current {
			return cycle[(i+1)%len(cycle)]
		}
	}

	return cycle[0]
}

// observedDecisionModels extracts the distinct tracked decision models of a
// snapshot (overflow buckets excluded — their attribution is unknown and
// disclosed in the export instead).
func observedDecisionModels(snap statistics.InteractionSnapshot) []string {
	seen := make(map[string]struct{})
	for _, bucket := range snap.Decision.Buckets {
		if bucket.DecisionModelOverflow || bucket.DecisionModel == nil {
			continue
		}
		if *bucket.DecisionModel == "" {
			// Unset decision model — never a valid configured ID. The All
			// cycle position already covers this traffic; adding "" as a
			// choice would duplicate it and wedge cycleValue on All (the
			// first empty entry always matches).
			continue
		}
		seen[*bucket.DecisionModel] = struct{}{}
	}
	models := make([]string, 0, len(seen))
	for model := range seen {
		models = append(models, model)
	}
	sort.Strings(models)

	return models
}

// handleStatsExport renders the versioned JSON export — plus the PNG
// report when a renderer is wired — from ONE snapshot taken under the
// session's scope and filters, delivered to the admin DM.
func (c *Controller) handleStatsExport(s *Session, fx *fx) error {
	if s.Screen.Kind != ScreenStatistics || c.stats == nil {
		return errInvalidArg
	}
	scope, filters := statsScopeOf(s.Screen), statsFiltersOf(s.Screen)
	snapshot := c.stats.InteractionSnapshot(scope, filters)
	stamp := c.manager.Now().Format("20060102-150405")

	// ONE snapshot feeds both artifacts: the PNG charts and the canonical
	// JSON must never disagree.
	input := pngreport.Report{Snapshot: snapshot, Scope: scope, Filters: filters}
	if filters.Profile != "" {
		// Custom profile IDs are opaque: the report names the profile.
		if adminconfig.IsCustomProfileID(adminconfig.InteractionProfile(filters.Profile)) {
			input.ProfileLabel = adminconfig.InteractionProfileLabel(adminconfig.InteractionProfile(filters.Profile))
		}
		// Markers reflect the CURRENT preset values; historical presets are
		// not reconstructible and are not pretended to be.
		if profile, ok := c.lookupProfile(adminconfig.InteractionProfile(filters.Profile)); ok {
			input.Annotations = &pngreport.ThresholdAnnotations{
				ProfileID:         string(profile.ID),
				ReactionThreshold: profile.ReactionThreshold,
				ReplyThreshold:    profile.ReplyThreshold,
				MaxIntrusion:      profile.MaxIntrusion,
			}
		}
	}
	if c.opts.StatsReport != nil {
		png, err := c.opts.StatsReport(input)
		if err != nil {
			// A rendering failure must not block the canonical export: the
			// photo is skipped, the JSON still delivered, and the admin
			// told why (sanitized — renderer errors carry no secrets, but
			// the notice stays generic regardless).
			fx.message = &TextMessage{Text: "⚠️ PNG report rendering failed — only the JSON export is attached."}
		} else {
			fx.photo = &PhotoPayload{
				Filename: "interaction-stats-" + stamp + ".png",
				Content:  png,
			}
		}
	}

	payload, err := statistics.InteractionJSON(snapshot, scope, filters)
	if err != nil {
		return err
	}
	fx.document = &DocumentPayload{
		Filename: "interaction-stats-" + stamp + ".json",
		Content:  payload,
	}

	return nil
}

// beginStatsReset arms a confirmation-gated GLOBAL statistics reset; a
// filtered view still resets the whole dataset and the description says so.
func (c *Controller) beginStatsReset(s *Session, kind ConfirmKind, description string) error {
	allowed := s.Screen.Kind == ScreenStatistics || (kind == ConfirmStatsTools && s.Screen.Kind == ScreenToolStats)
	if !allowed || c.stats == nil {
		return errInvalidArg
	}
	s.PushScreen(confirmState(description, true, 0, ""))
	s.Confirm = &PendingConfirm{Kind: kind}
	s.MarkRerender()

	return nil
}

// interactionStatsData assembles the interaction view of the statistics
// screen from one snapshot under the session's scope and filters. chatName
// labels a chat-scoped view (empty for global).
func (c *Controller) interactionStatsData(state ScreenState, chatName string) *InteractionStatsView {
	scope, filters := statsScopeOf(state), statsFiltersOf(state)
	snapshot := c.stats.InteractionSnapshot(scope, filters)

	view := &InteractionStatsView{
		Mode:            snapshot.Mode,
		RubricVersion:   snapshot.RubricVersion,
		PeriodStartedAt: snapshot.Period.StartedAt,
		PeriodResets:    snapshot.Period.Resets,
		ScopeLabel:      "Global",
		ProfileLabel:    statsFilterLabel(state.StatsProfile),
		ModelLabel:      statsFilterLabel(state.StatsModel),
		// A narrowed view with nothing selected must not claim the dataset
		// is empty: observations may live outside the selection.
		Narrowed: state.StatsProfile != "" || state.StatsModel != "" || state.ChatID != 0,
	}
	if state.ChatID != 0 {
		view.ScopeLabel = chatName
	}

	var warnings []string
	if !snapshot.FilteredTotalsExact {
		warnings = append(warnings, "filtered totals may be incomplete: overflow folding is active (see the export notes)")
	}
	if snapshot.UntrackedSelection != "" {
		warnings = append(warnings, snapshot.UntrackedSelection)
	}
	switch snapshot.Persistence.State {
	case statistics.PersistWriteFailing:
		warnings = append(warnings, "saving statistics is failing; recent data is held in memory and retried")
	case statistics.PersistDisabledNewerFormat, statistics.PersistDisabledQuarantineFailed:
		warnings = append(warnings, "persistence is disabled ("+persistenceReason(snapshot.Persistence.State)+"); statistics are memory-only")
	case statistics.PersistEnabled, statistics.PersistNotConfigured:
	}
	view.Warning = strings.Join(warnings, "; ")

	decision, execution := snapshot.Decision.Totals, snapshot.Execution.Totals
	view.HasData = decision.Outcomes.Sum() > 0 || execution.DispatchedReact+execution.DispatchedReply > 0 ||
		(snapshot.Preflight != nil && snapshot.Preflight.Totals.Sum() > 0) ||
		(snapshot.Submission != nil && snapshot.Submission.Submitted > 0)
	if !view.HasData {
		return view
	}

	// The submission ledger is chat-keyed: under profile/model filters it is
	// omitted from the snapshot and the screen says so instead of showing a
	// misleading zero.
	if snapshot.Submission != nil {
		view.Summary = append(view.Summary,
			fmt.Sprintf("Eligible %d (rejected %d, accepted-cancelled %d)",
				snapshot.Submission.Accepted(), snapshot.Submission.SubmitRejected, snapshot.Submission.AcceptedThenCancelled))
	} else {
		view.Summary = append(view.Summary, "Eligible omitted under filters")
	}
	if snapshot.Preflight != nil && snapshot.Preflight.Totals.Sum() > 0 {
		view.Summary = append(view.Summary, fmt.Sprintf("Preflight skips %d", snapshot.Preflight.Totals.Sum()))
	}
	view.Summary = append(view.Summary, fmt.Sprintf("Evaluated %d · selected %d (%s)",
		decision.EvaluatedAttempts,
		decision.Outcomes.SelectedReact+decision.Outcomes.SelectedReply,
		selectedShare(decision.Outcomes.SelectedReact+decision.Outcomes.SelectedReply, decision.EvaluatedAttempts)))
	view.Summary = append(view.Summary, fmt.Sprintf("Veto/ignore/below %d · invalid evidence %d",
		decision.Outcomes.SelectedIgnoreVeto+decision.Outcomes.SelectedIgnoreBelow+decision.Outcomes.NoopProfileDisabled,
		decision.Outcomes.EvidenceInvalid))
	view.Summary = append(view.Summary, fmt.Sprintf("Executed %d turns · reactions %d · texts %d · other effects %d",
		execution.DispatchedReact+execution.DispatchedReply,
		execution.ReactionsConfirmed, execution.TextsConfirmed, execution.OtherSideEffects))
	view.Summary = append(view.Summary, fmt.Sprintf("Without effect %d · failed %d (timeout %d, cancelled %d, generation %d, delivery %d)",
		execution.TurnsWithoutEffect, execution.TurnsFailed,
		execution.Failures.Timeout, execution.Failures.Cancelled, execution.Failures.Generation, execution.Failures.Delivery))
	// Operations open at a restart are reconciled, never invented as outcomes.
	var interruptedSubmissions uint64
	if snapshot.Submission != nil {
		interruptedSubmissions = snapshot.Submission.InterruptedByRestart
	}
	if interruptedSubmissions > 0 || execution.TurnsInterrupted > 0 {
		view.Summary = append(view.Summary, fmt.Sprintf("Interrupted by restart: %d decisions · %d turns", interruptedSubmissions, execution.TurnsInterrupted))
	}

	return view
}

// statsFilterLabel renders a filter value (empty = unfiltered).
func statsFilterLabel(value string) string {
	if value == "" {
		return "All"
	}

	return adminconfig.InteractionProfileLabel(adminconfig.InteractionProfile(value))
}

// selectedShare renders the selected share of evaluated decisions (n/a
// without evaluations — never a fabricated zero).
func selectedShare(selected, evaluated uint64) string {
	if evaluated == 0 {
		return "n/a"
	}

	return fmt.Sprintf("%.1f%%", float64(selected)/float64(evaluated)*100)
}

func hasPromptFileExtension(filename string) bool {
	lower := strings.ToLower(filename)
	dot := strings.LastIndex(lower, ".")
	if dot < 0 {
		return false
	}

	switch lower[dot:] {
	case ".txt", ".md":
		return true
	default:
		return false
	}
}

func unmatchedFeedback(in ReplyInput) *TextMessage {
	if !in.TextAvailable {
		return &TextMessage{Text: msgUnmatchedReply}
	}

	return &TextMessage{Text: msgInputInactive}
}

func stringInputPrompt(spec adminconfig.FieldSpec, current string) string {
	text := AdminInputMarker + " — " + spec.Label + "\n\nSend the new value as a reply to this message."
	if spec.Multiline {
		text += " Line breaks are preserved."
	}
	// The current value is previewed, never embedded whole: a field at its
	// maximum length (decision_instructions allows 4000) would push the
	// ForceReply prompt over Telegram's message limit and break the edit
	// flow before it starts.
	if current != "" {
		text += "\nCurrent: " + truncateRunes(current, stringInputPromptPreviewRunes)
		if utf8.RuneCountInString(current) > stringInputPromptPreviewRunes {
			text += fmt.Sprintf(" (%d characters total)", utf8.RuneCountInString(current))
		}
	}
	if spec.MaxLen > 0 {
		text += fmt.Sprintf("\nUp to %d bytes.", spec.MaxLen)
	}
	if spec.ASCIIOnly {
		text += " Plain ASCII characters only."
	}
	if spec.Help != "" {
		text += "\n\n" + spec.Help
	}
	if constraints := spec.ConstraintsLine(); constraints != "" {
		text += "\n" + constraints
	}
	if examples := inputExamples[spec.Kind]; examples != "" {
		text += "\n" + examples
	}

	return text
}

// inputExamples shows the accepted notation of the numeric kinds.
var inputExamples = map[adminconfig.FieldKind]string{
	adminconfig.KindInt:      "Send a whole number.",
	adminconfig.KindDuration: "Examples: 45s, 2m30s, 1h, 12h.",
	adminconfig.KindByteSize: "Examples: 524288, 512KiB, 4MiB.",
}

// stringInputPromptPreviewRunes bounds the current-value preview in input
// prompts, keeping every prompt far below Telegram's 4096-character
// message limit at any stored value length.
const stringInputPromptPreviewRunes = 200

func searchInputPrompt() string {
	return AdminInputMarker + " — Chat search\n\n" +
		"Send the search query as a reply (title, @username, or exact chat ID). Send - to clear the search."
}

func promptTextInputPrompt(feature adminconfig.PromptFeature, scopeChatID int64) string {
	if feature == decisionInstructions {
		return AdminInputMarker + " — " + promptFeatureLabel(feature) + " (" + promptScopeLabel(scopeChatID) + ")\n\n" +
			fmt.Sprintf("Send the new instructions as a reply to this message (at most %d bytes).", promptBodyLimit(feature))
	}

	return AdminInputMarker + " — " + promptFeatureLabel(feature) + " template (" + promptScopeLabel(scopeChatID) + ")\n\n" +
		"Send the complete new template as a reply to this message. " +
		"Tip: download the current template first and edit it; placeholders like {{.Language}} or {{.BotUsername}} stay intact."
}

func promptUploadPrompt(feature adminconfig.PromptFeature, scopeChatID int64) string {
	if feature == decisionInstructions {
		return AdminInputMarker + " — " + promptFeatureLabel(feature) + " upload (" + promptScopeLabel(scopeChatID) + ")\n\n" +
			fmt.Sprintf("Reply to this message with a .txt or .md document (UTF-8, at most %d bytes).", promptBodyLimit(feature))
	}

	return AdminInputMarker + " — " + promptFeatureLabel(feature) + " template upload (" + promptScopeLabel(scopeChatID) + ")\n\n" +
		"Reply to this message with a .txt or .md document (UTF-8, at most 32 KiB)."
}

func pickerPromptText() string {
	return AdminInputMarker + " — Add chat\n\n" +
		"Use the shared-chat button below to pick a chat (the bot does not need to be a member). " +
		"Alternatively reply to this message with the numeric chat ID."
}

func promptScopeLabel(scopeChatID int64) string {
	if scopeChatID == 0 {
		return "global"
	}

	return "chat"
}

func randomRequestID() int {
	var buffer [4]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		return 1
	}

	id := int(binary.BigEndian.Uint32(buffer[:]) & 0x7fffffff)
	if id == 0 {
		return 1
	}

	return id
}
