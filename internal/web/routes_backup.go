package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/backup"
)

const (
	// minPassphraseLength is the shortest passphrase the export accepts, in
	// characters. An empty one is allowed and exports an unencrypted file.
	minPassphraseLength = 8

	// backupFileField is the name of the upload field.
	backupFileField = "backup"

	// backupFileExtension is the extension of a backup file.
	backupFileExtension = ".torbak"
)

// The passphrase is user input for one request. It is read from the form,
// handed to the codec and forgotten: it is never logged, stored, put in an
// error message or echoed into a page (the password inputs render empty). It
// is deliberately not registered in the secret scrubber (internal/app
// scrubbing.go): that registry holds configuration values, and this value
// never enters configuration, errors or logs.

func (s *Server) registerBackupRoutes() {
	s.handle("GET /global/backup", s.handleBackupPage)
	s.handle("POST /global/backup/export", s.handleBackupExport)
	s.handle("POST /global/backup/import", s.handleBackupImport)
	s.handle("POST /global/backup/apply", s.handleBackupApply)
	s.handle("POST /global/backup/cancel", s.handleBackupCancel)
}

// backupPageData is the data of backup.html.
type backupPageData struct {
	MinPassphrase int
	MaxFileKiB    int
	Extension     string
	// ExportError and ImportError are refusals shown in their card.
	ExportError string
	ImportError string
	// ExportWarning is shown when the export could not be produced because
	// the file would be too large to import again.
	ExportWarning string
	// Problems lists what is wrong with an uploaded file's content, one
	// line each; MoreProblems counts the ones left out.
	Problems     []string
	MoreProblems int
}

func (s *Server) renderBackupPage(w http.ResponseWriter, r *http.Request, status int, data backupPageData) {
	data.MinPassphrase = minPassphraseLength
	data.MaxFileKiB = backup.MaxFileSize / 1024
	data.Extension = backupFileExtension

	s.pageStatus(w, r, status, "backup", data)
}

func (s *Server) handleBackupPage(w http.ResponseWriter, r *http.Request) {
	s.renderBackupPage(w, r, http.StatusOK, backupPageData{})
}

// backupFailed is the answer to a failure that is not the admin's mistake.
func (s *Server) backupFailed(w http.ResponseWriter, r *http.Request, what string, err error) {
	// The admin closed the page (or the browser gave up) while the request
	// ran, for example during the key derivation: nobody is waiting for an
	// answer and nothing is wrong, so no error log, no 500.
	if errors.Is(err, context.Canceled) {
		s.logger.Debug("web backup request cancelled by the client", "step", what)

		return
	}

	s.logger.Error("web backup failed", "step", what, "error", err)
	s.errorPage(w, r, http.StatusInternalServerError, "Backup unavailable", "The request could not be completed. Try again, and check the logs if it persists.")
}

// exportPassphraseProblem checks the export form's passphrase rules and
// returns the message to show, or "" when the form is acceptable.
func exportPassphraseProblem(passphrase, confirmation string, unencrypted bool) string {
	switch {
	case passphrase == "" && confirmation != "":
		return "The passphrases do not match."
	case passphrase == "" && !unencrypted:
		return "Enter a passphrase, or tick \"Export without encryption\"."
	case passphrase != "" && unencrypted:
		return "You typed a passphrase and also chose to export without encryption. Clear the passphrase or untick the box."
	case passphrase == "":
		return ""
	case utf8.RuneCountInString(passphrase) < minPassphraseLength:
		return fmt.Sprintf("The passphrase must have at least %d characters.", minPassphraseLength)
	case passphrase != confirmation:
		return "The passphrases do not match."
	}

	return ""
}

func (s *Server) handleBackupExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	passphrase := r.PostFormValue("passphrase")

	if msg := exportPassphraseProblem(passphrase, r.PostFormValue("passphrase_confirm"), r.PostFormValue("unencrypted") == "1"); msg != "" {
		s.logger.Info("web backup export refused", "reason", "passphrase_rules")
		s.renderBackupPage(w, r, http.StatusUnprocessableEntity, backupPageData{ExportError: msg})

		return
	}

	snap, err := s.deps.Admin.ExportSnapshot(ctx)
	if err != nil {
		s.backupFailed(w, r, "export", err)

		return
	}

	snap.AppVersion = s.deps.BuildInfo.Version

	payload, err := adminconfig.EncodeSnapshot(snap)
	if err != nil {
		s.backupFailed(w, r, "encode", err)

		return
	}

	file, err := backup.Encode(ctx, payload, passphrase)
	if errors.Is(err, backup.ErrTooLarge) {
		s.logger.Info("web backup export refused", "reason", "too_large", "payload_bytes", len(payload))
		s.renderBackupPage(w, r, http.StatusUnprocessableEntity, backupPageData{ExportWarning: fmt.Sprintf(
			"The configuration is too large to export: the file would exceed %d KiB, the most an import accepts, so it could not be restored. "+
				"Shorten the longest prompts or remove unused chat overrides and try again.", backup.MaxFileSize/1024)})

		return
	}

	if err != nil {
		s.backupFailed(w, r, "encrypt", err)

		return
	}

	s.logger.Info("web backup exported", "encrypted", passphrase != "", "bytes", len(file),
		"chats", len(snap.Chats), "prompts", len(snap.Prompts), "allowlist", len(snap.Access.Allowlist),
		"profiles", len(snap.CustomProfiles))

	s.recordAudit(r, audit.Event{
		Action: audit.ActionBackupExport, Scope: audit.ScopeGlobal, Target: "configuration",
		Detail: "encrypted: " + yesNo(passphrase != ""),
	})

	name := "bot-settings-" + s.now().UTC().Format("20060102-150405") + backupFileExtension

	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
	h.Set("Content-Length", strconv.Itoa(len(file)))
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(file)
}

// importRefused renders the backup page with a refusal of the upload.
func (s *Server) importRefused(w http.ResponseWriter, r *http.Request, status int, reason, message string, problems []string, more int) {
	s.logger.Info("web backup import refused", "reason", reason, "problems", len(problems)+more)
	s.renderBackupPage(w, r, status, backupPageData{ImportError: message, Problems: problems, MoreProblems: more})
}

// readUpload returns the uploaded backup file, or an HTTP status and message
// when there is none or it is too large.
func readUpload(r *http.Request) (data []byte, status int, message string) {
	if r.MultipartForm == nil || len(r.MultipartForm.File[backupFileField]) == 0 {
		return nil, http.StatusUnprocessableEntity, "Choose a backup file to import."
	}

	header := r.MultipartForm.File[backupFileField][0]
	tooLarge := fmt.Sprintf("The file is too large: a backup is at most %d KiB.", backup.MaxFileSize/1024)

	if header.Size > backup.MaxFileSize {
		return nil, http.StatusRequestEntityTooLarge, tooLarge
	}

	file, err := header.Open()
	if err != nil {
		return nil, http.StatusUnprocessableEntity, "The file could not be read."
	}

	defer func() { _ = file.Close() }()

	data, err = io.ReadAll(io.LimitReader(file, backup.MaxFileSize+1))
	if err != nil {
		return nil, http.StatusUnprocessableEntity, "The file could not be read."
	}

	if len(data) > backup.MaxFileSize {
		return nil, http.StatusRequestEntityTooLarge, tooLarge
	}

	return data, 0, ""
}

// decodeRefusal maps a codec error to the answer for the admin: the reason
// for the log (a category, never the error text), the status and the message.
// A wrong passphrase and a damaged file are one answer on purpose: the codec
// cannot tell them apart and the page must not suggest it can.
func decodeRefusal(err error) (reason string, status int, message string, ok bool) {
	switch {
	case errors.Is(err, backup.ErrWrongPassphrase), errors.Is(err, backup.ErrCorrupt):
		return "wrong_passphrase_or_damaged", http.StatusUnprocessableEntity, "The passphrase is wrong or the file is damaged.", true
	case errors.Is(err, backup.ErrNotBackup):
		return "not_a_backup", http.StatusUnprocessableEntity, "This is not a backup file.", true
	case errors.Is(err, backup.ErrUnsupportedVersion):
		return "unsupported_version", http.StatusUnprocessableEntity, "This backup uses a file format version this bot does not read. Update the bot, or export the backup again with this version.", true
	case errors.Is(err, backup.ErrBadParams):
		return "bad_header", http.StatusUnprocessableEntity, "The file header is not valid. The file is damaged or was not made by this bot.", true
	case errors.Is(err, backup.ErrPassphraseRequired):
		return "passphrase_required", http.StatusUnprocessableEntity, "This file is encrypted. Enter its passphrase.", true
	case errors.Is(err, backup.ErrTooLarge):
		return "too_large", http.StatusRequestEntityTooLarge, fmt.Sprintf("The file is too large: a backup is at most %d KiB (%d MiB unpacked).", backup.MaxFileSize/1024, backup.MaxPayloadSize/(1<<20)), true
	}

	return "", 0, "", false
}

func (s *Server) handleBackupImport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Large uploads spill to temporary files; remove them as soon as the
	// request is done (the server does too, after the handler returns).
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	upload, status, message := readUpload(r)
	if upload == nil {
		s.importRefused(w, r, status, "no_file_or_too_large", message, nil, 0)

		return
	}

	passphrase := r.PostFormValue("passphrase")

	payload, encrypted, err := backup.Decode(ctx, upload, passphrase)
	if err != nil {
		if reason, status, message, ok := decodeRefusal(err); ok {
			s.importRefused(w, r, status, reason, message, nil, 0)

			return
		}

		s.backupFailed(w, r, "decode", err)

		return
	}

	// A passphrase for a file that is not encrypted is a mistake worth
	// stopping on: the admin believes the file is protected.
	if passphrase != "" && !encrypted {
		s.importRefused(w, r, http.StatusUnprocessableEntity, "passphrase_for_unencrypted_file",
			"This file is not encrypted. Clear the passphrase to import it.", nil, 0)

		return
	}

	snap, err := adminconfig.DecodeSnapshot(payload)
	if err != nil {
		message := "The backup content is not valid: it is damaged or was not made by this bot."
		if errors.Is(err, adminconfig.ErrSnapshotSchema) {
			message = "This backup uses a newer settings layout than this bot reads. Update the bot, or export the backup again with this version."
		}

		s.importRefused(w, r, http.StatusUnprocessableEntity, "bad_content", message, nil, 0)

		return
	}

	if err := s.deps.Admin.ValidateSnapshot(snap); err != nil {
		var invalid *adminconfig.SnapshotInvalidError
		if !errors.As(err, &invalid) {
			s.backupFailed(w, r, "validate", err)

			return
		}

		problems := make([]string, 0, len(invalid.Problems))
		for _, problem := range invalid.Problems {
			problems = append(problems, problem.String())
		}

		s.importRefused(w, r, http.StatusUnprocessableEntity, "invalid_content",
			"The backup cannot be imported: its content is not valid for this bot. Nothing was changed.", problems, invalid.More)

		return
	}

	sess, _ := sessionOf(r)

	fingerprint, view, err := s.buildReview(ctx, snap)
	if err != nil {
		s.backupFailed(w, r, "review", err)

		return
	}

	token, err := s.pending.put(sess.ID, snap, fingerprint, encrypted)
	if err != nil {
		s.backupFailed(w, r, "pending", err)

		return
	}

	view.Token, view.Encrypted = token, encrypted

	s.logger.Info("web backup import reviewed", "encrypted", encrypted, "changes", view.ChangeCount,
		"chats", len(snap.Chats), "prompts", len(snap.Prompts), "profiles", len(snap.CustomProfiles))
	s.pageStatus(w, r, http.StatusOK, "backup_review", view)
}

func (s *Server) handleBackupApply(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, _ := sessionOf(r)

	if r.PostFormValue("confirm") != "1" {
		s.logger.Info("web backup import refused", "reason", "not_confirmed")
		s.flash(r, Flash{Kind: "error", Text: "Nothing was imported: the import was not confirmed on the review page."})
		http.Redirect(w, r, "/global/backup", http.StatusSeeOther)

		return
	}

	token := r.PostFormValue("token")

	pending, ok := s.pending.get(sess.ID, token)
	if !ok {
		s.logger.Info("web backup import refused", "reason", "no_pending_import")
		s.errorPage(w, r, http.StatusNotFound, "Import not found",
			"There is no import waiting for confirmation: it may have expired, been applied or cancelled. Upload the file again.")

		return
	}

	err := s.deps.Admin.ReplaceConfiguration(ctx, pending.Snapshot, pending.Fingerprint, sess.UserID)

	switch {
	case errors.Is(err, adminconfig.ErrSnapshotStale):
		s.reviewAgain(w, r, pending, token)
	case err != nil:
		var invalid *adminconfig.SnapshotInvalidError
		if errors.As(err, &invalid) {
			// The file was valid at review time: a prompt validator or a
			// catalogue changed since. Drop it so it is reviewed afresh.
			s.pending.drop(sess.ID)
			s.logger.Info("web backup import refused", "reason", "invalid_content", "problems", len(invalid.Problems)+invalid.More)
			s.renderBackupPage(w, r, http.StatusUnprocessableEntity, backupPageData{
				ImportError: "The backup is no longer valid for this bot. Nothing was changed.",
			})

			return
		}

		s.backupFailed(w, r, "apply", err)
	default:
		s.pending.drop(sess.ID)
		s.logger.Info("web backup import applied", "encrypted", pending.Encrypted,
			"chats", len(pending.Snapshot.Chats), "prompts", len(pending.Snapshot.Prompts), "profiles", len(pending.Snapshot.CustomProfiles))
		s.flash(r, Flash{Kind: "ok", Text: "Configuration restored from backup."})
		http.Redirect(w, r, "/global/settings", http.StatusSeeOther)
	}
}

// reviewAgain answers a stale apply: the configuration changed since the
// review, so nothing was written and the review is recomputed against what is
// stored now. The pending snapshot stays; a new confirmation applies it.
func (s *Server) reviewAgain(w http.ResponseWriter, r *http.Request, pending pendingImport, token string) {
	sess, _ := sessionOf(r)

	fingerprint, view, err := s.buildReview(r.Context(), pending.Snapshot)
	if err != nil {
		s.backupFailed(w, r, "review", err)

		return
	}

	fresh, ok := s.pending.refresh(sess.ID, token, fingerprint)
	if !ok {
		s.errorPage(w, r, http.StatusNotFound, "Import not found",
			"There is no import waiting for confirmation: it may have expired, been applied or cancelled. Upload the file again.")

		return
	}

	view.Token, view.Encrypted, view.Stale = fresh, pending.Encrypted, true

	s.logger.Info("web backup import refused", "reason", "stale", "changes", view.ChangeCount)
	s.pageStatus(w, r, http.StatusConflict, "backup_review", view)
}

func (s *Server) handleBackupCancel(w http.ResponseWriter, r *http.Request) {
	if sess, ok := sessionOf(r); ok {
		s.pending.drop(sess.ID)
	}

	s.logger.Info("web backup import cancelled")
	s.flash(r, Flash{Kind: "ok", Text: "Import cancelled. Nothing was changed."})
	http.Redirect(w, r, "/global/backup", http.StatusSeeOther)
}

// chatNames maps every chat the bot knows to its display name.
func (s *Server) chatNames(ctx context.Context) (map[int64]string, error) {
	chats, err := s.deps.Admin.ChatList(ctx)
	if err != nil {
		return nil, fmt.Errorf("list chats: %w", err)
	}

	names := make(map[int64]string, len(chats))
	for _, chat := range chats {
		names[chat.ChatID] = chatEntryName(chat)
	}

	return names, nil
}

// chatLabel names a chat for the review: the catalog name with the id, or
// "chat <id>" for one the bot has not seen.
func chatLabel(names map[int64]string, id int64) string {
	if name, ok := names[id]; ok && name != strconv.FormatInt(id, 10) {
		return fmt.Sprintf("%s (%d)", name, id)
	}

	return fmt.Sprintf("chat %d", id)
}

// buildReview computes the review of replacing the current configuration with
// snap, and the fingerprint of the configuration it was computed against.
// The fingerprint is read before the configuration: a change in between makes
// the apply stale (and shows a fresh review), never silently unreviewed.
func (s *Server) buildReview(ctx context.Context, snap adminconfig.Snapshot) (string, backupReviewData, error) {
	fingerprint, err := s.deps.Admin.Fingerprint(ctx)
	if err != nil {
		return "", backupReviewData{}, fmt.Errorf("fingerprint: %w", err)
	}

	current, err := s.deps.Admin.ExportSnapshot(ctx)
	if err != nil {
		return "", backupReviewData{}, fmt.Errorf("export current: %w", err)
	}

	names, err := s.chatNames(ctx)
	if err != nil {
		return "", backupReviewData{}, err
	}

	changes := adminconfig.DiffSnapshot(current, snap)

	return fingerprint, newBackupReview(snap, current, changes, names, s.deps.Deployment), nil
}

// yesNo spells a flag the way audit details do.
func yesNo(flag bool) string {
	if flag {
		return "yes"
	}

	return "no"
}
