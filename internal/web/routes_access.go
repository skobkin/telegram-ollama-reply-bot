package web

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// allowlistPerPage is the page size of the allowlist table.
const allowlistPerPage = 50

// returnChat, posted as "return", sends the admin back to the chat's page
// instead of the access page after an allowlist change.
const returnChat = "chat"

func (s *Server) registerAccessRoutes() {
	s.handle("GET /access", s.handleAccess)
	s.handle("GET /access/policy/{policy}", s.handlePolicyConfirm)
	s.handle("POST /access/policy", s.handlePolicy)
	s.handle("GET /access/remove/{id}", s.handleRemoveConfirm)
	s.handle("POST /access/allowlist", s.handleAllowlist)
}

// accessRow is one allowlisted chat.
type accessRow struct {
	ID         int64
	Name, Type string
	Added      string
	Known      bool
	RemoveHref string
	ChatHref   string
}

// accessData is the data of access.html.
type accessData struct {
	Policy       string
	PolicyText   string
	Count        int
	Rows         []accessRow
	Page, Pages  int
	PrevHref     string
	NextHref     string
	SwitchTo     string
	SwitchHref   string
	SwitchDanger bool
}

func policyText(policy adminconfig.AccessPolicy) string {
	if policy == adminconfig.AccessPolicyAllowlist {
		return "Only allowlisted chats are served (admin DMs are always exempt)."
	}

	return "Every chat is served; allowlist membership is kept for reference."
}

func (s *Server) handleAccess(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	summary, err := s.deps.Admin.AccessSummary(ctx)
	if err != nil {
		s.chatFailed(w, r, "access", err)

		return
	}

	entries, err := s.deps.Admin.Allowlist(ctx)
	if err != nil {
		s.chatFailed(w, r, "access", err)

		return
	}

	rows := make([]accessRow, 0, len(entries))

	for _, entry := range entries {
		row := accessRow{
			ID: entry.ChatID, Name: chatName(entry.ChatID, entry.Title, entry.DisplayName, entry.Username),
			Type: entry.ChatType, Known: entry.ChatType != "",
			RemoveHref: fmt.Sprintf("/access/remove/%d", entry.ChatID), ChatHref: chatHref(entry.ChatID, ""),
		}
		if !entry.AddedAt.IsZero() {
			row.Added = entry.AddedAt.UTC().Format("2006-01-02")
		}

		rows = append(rows, row)
	}

	sort.SliceStable(rows, func(i, j int) bool {
		a, b := strings.ToLower(rows[i].Name), strings.ToLower(rows[j].Name)
		if a != b {
			return a < b
		}

		return rows[i].ID < rows[j].ID
	})

	pages := max(1, (len(rows)+allowlistPerPage-1)/allowlistPerPage)
	pageNo, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageNo = min(max(pageNo, 1), pages)

	data := accessData{
		Policy: string(summary.Policy), PolicyText: policyText(summary.Policy), Count: len(rows),
		Page: pageNo, Pages: pages,
		Rows: rows[(pageNo-1)*allowlistPerPage : min(pageNo*allowlistPerPage, len(rows))],
	}

	if pageNo > 1 {
		data.PrevHref = "/access?page=" + strconv.Itoa(pageNo-1)
	}

	if pageNo < pages {
		data.NextHref = "/access?page=" + strconv.Itoa(pageNo+1)
	}

	if summary.Policy == adminconfig.AccessPolicyAllowlist {
		data.SwitchTo, data.SwitchDanger = string(adminconfig.AccessPolicyAllowAll), true
	} else {
		data.SwitchTo = string(adminconfig.AccessPolicyAllowlist)
	}

	data.SwitchHref = "/access/policy/" + data.SwitchTo

	s.page(w, r, "access", data)
}

// policyConfirmation words the switch as the Telegram menu does.
func (s *Server) policyConfirmation(r *http.Request, policy adminconfig.AccessPolicy) (confirmData, error) {
	data := confirmData{
		Heading: "Switch the access policy to " + string(policy) + "?",
		Action:  "/access/policy",
		Fields:  []confirmField{{Name: "policy", Value: string(policy)}},
		Button:  "Switch to " + string(policy),
		Cancel:  "/access",
	}

	if policy == adminconfig.AccessPolicyAllowAll {
		data.Danger = true
		data.Lines = []string{
			"EVERY chat will be able to use the bot. Allowlist membership is kept but not enforced. Reminders will deliver to all chats again.",
		}

		return data, nil
	}

	summary, err := s.deps.Admin.AccessSummary(r.Context())
	if err != nil {
		return confirmData{}, fmt.Errorf("read access summary: %w", err)
	}

	data.Lines = []string{"Only allowlisted chats and admin DMs will be served. Reminders to other chats stop delivering."}
	if summary.AllowlistCount == 0 {
		data.Warning = "The allowlist is EMPTY: all ordinary chats will be denied."
	}

	return data, nil
}

// policyFrom reads a policy name, false when it is not a policy.
func policyFrom(raw string) (adminconfig.AccessPolicy, bool) {
	policy := adminconfig.AccessPolicy(raw)

	return policy, adminconfig.IsValidAccessPolicy(policy)
}

func (s *Server) handlePolicyConfirm(w http.ResponseWriter, r *http.Request) {
	policy, ok := policyFrom(r.PathValue("policy"))
	if !ok {
		s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such access policy.")

		return
	}

	current, err := s.deps.Admin.AccessPolicy(r.Context())
	if err != nil {
		s.chatFailed(w, r, "policy", err)

		return
	}

	if current == policy {
		s.flash(r, Flash{Kind: "warn", Text: "Policy " + string(policy) + " is already active."})
		http.Redirect(w, r, "/access", http.StatusSeeOther)

		return
	}

	data, err := s.policyConfirmation(r, policy)
	if err != nil {
		s.chatFailed(w, r, "policy", err)

		return
	}

	s.page(w, r, "confirm", data)
}

func (s *Server) handlePolicy(w http.ResponseWriter, r *http.Request) {
	policy, ok := policyFrom(r.PostFormValue("policy"))
	if !ok {
		s.errorPage(w, r, http.StatusBadRequest, "Unknown policy", "That is not an access policy. Supported values: allowlist, allow_all.")

		return
	}

	// Only the confirmation page posts the confirmation: anything else is
	// sent there and changes nothing.
	if r.PostFormValue("confirm") != "1" {
		http.Redirect(w, r, "/access/policy/"+string(policy), http.StatusSeeOther)

		return
	}

	// The confirmation page was rendered earlier: the policy may have been
	// switched meanwhile. Writing it again would only rewrite the audit
	// fields.
	current, err := s.deps.Admin.AccessPolicy(r.Context())
	if err != nil {
		s.chatFailed(w, r, "policy", err)

		return
	}

	if current == policy {
		s.flash(r, Flash{Kind: "warn", Text: "Policy " + string(policy) + " is already active."})
		http.Redirect(w, r, "/access", http.StatusSeeOther)

		return
	}

	if err := s.deps.Admin.SetAccessPolicy(r.Context(), policy, adminID(r)); err != nil {
		s.chatFailed(w, r, "policy", err)

		return
	}

	s.logger.Info("web access policy changed", "policy", string(policy))
	s.flash(r, Flash{Kind: "ok", Text: "Policy switched to " + string(policy) + "."})
	http.Redirect(w, r, "/access", http.StatusSeeOther)
}

// allowlistTarget is where an allowlist change leads back to.
func allowlistTarget(r *http.Request, chatID int64) string {
	if chatID != 0 && r.PostFormValue("return") == returnChat {
		return chatHref(chatID, "")
	}

	return "/access"
}

// parseChatID reads a chat id the way the URLs do: the canonical text of a
// non-zero int64.
func parseChatID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id == 0 || strconv.FormatInt(id, 10) != raw {
		return 0, false
	}

	return id, true
}

func (s *Server) handleRemoveConfirm(w http.ResponseWriter, r *http.Request) {
	id, ok := parseChatID(r.PathValue("id"))
	if !ok {
		s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such chat.")

		return
	}

	listed, err := s.allowlistedSet(r.Context())
	if err != nil {
		s.chatFailed(w, r, "access", err)

		return
	}

	back := "/access"
	if r.URL.Query().Get("return") == returnChat {
		back = chatHref(id, "")
	}

	if !listed[id] {
		s.flash(r, Flash{Kind: "warn", Text: "That chat is not on the allowlist."})
		http.Redirect(w, r, back, http.StatusSeeOther)

		return
	}

	info, err := s.lookupChat(r.Context(), id)
	if err != nil {
		s.chatFailed(w, r, "access", err)

		return
	}

	label := info.Name
	if info.Known {
		label = fmt.Sprintf("%s (%d)", info.Name, id)
	}

	fields := []confirmField{{Name: "chat", Value: strconv.FormatInt(id, 10)}, {Name: "action", Value: "remove"}}
	if back != "/access" {
		fields = append(fields, confirmField{Name: "return", Value: returnChat})
	}

	s.page(w, r, "confirm", confirmData{
		Heading: "Remove " + label + " from the allowlist?",
		Lines:   []string{"Under the allowlist policy the chat will stop being served. The policy itself stays unchanged."},
		Action:  "/access/allowlist",
		Fields:  fields,
		Button:  "Remove from allowlist",
		Danger:  true,
		Cancel:  back,
	})
}

// handleAllowlist adds a chat the bot knows to the allowlist, or removes one
// after the confirmation page.
func (s *Server) handleAllowlist(w http.ResponseWriter, r *http.Request) {
	id, valid := parseChatID(strings.TrimSpace(r.PostFormValue("chat")))
	target := allowlistTarget(r, id)

	switch r.PostFormValue("action") {
	case "add":
		s.allowlistAdd(w, r, id, valid, target)
	case "remove":
		s.allowlistRemove(w, r, id, valid, target)
	default:
		s.errorPage(w, r, http.StatusBadRequest, "Unknown action", "The request names no allowlist action.")
	}
}

func (s *Server) allowlistAdd(w http.ResponseWriter, r *http.Request, id int64, valid bool, target string) {
	ctx := r.Context()

	refuse := func(text string) {
		s.flash(r, Flash{Kind: "error", Text: text})
		http.Redirect(w, r, target, http.StatusSeeOther)
	}

	if !valid {
		refuse("That is not a chat id. Use a number as the Chats page shows it.")

		return
	}

	info, err := s.lookupChat(ctx, id)
	if err != nil {
		s.chatFailed(w, r, "allowlist", err)

		return
	}

	if !info.Known {
		refuse(fmt.Sprintf("Chat %d is not known to the bot. A chat appears on the Chats page after the bot has seen it.", id))

		return
	}

	listed, err := s.allowlistedSet(ctx)
	if err != nil {
		s.chatFailed(w, r, "allowlist", err)

		return
	}

	if listed[id] {
		s.flash(r, Flash{Kind: "warn", Text: info.Name + " is already on the allowlist."})
		http.Redirect(w, r, target, http.StatusSeeOther)

		return
	}

	if err := s.deps.Admin.SetAllowlist(ctx, id, true, adminID(r)); err != nil {
		s.chatFailed(w, r, "allowlist", err)

		return
	}

	s.logger.Info("web allowlist chat added", "chat_id", id)
	s.flash(r, Flash{Kind: "ok", Text: info.Name + " added to the allowlist."})
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) allowlistRemove(w http.ResponseWriter, r *http.Request, id int64, valid bool, target string) {
	if !valid {
		s.flash(r, Flash{Kind: "error", Text: "That is not a chat id."})
		http.Redirect(w, r, target, http.StatusSeeOther)

		return
	}

	// Only the confirmation page posts the confirmation: anything else is
	// sent there and changes nothing.
	if r.PostFormValue("confirm") != "1" {
		confirm := fmt.Sprintf("/access/remove/%d", id)
		if r.PostFormValue("return") == returnChat {
			confirm += "?" + url.Values{"return": {returnChat}}.Encode()
		}

		http.Redirect(w, r, confirm, http.StatusSeeOther)

		return
	}

	listed, err := s.allowlistedSet(r.Context())
	if err != nil {
		s.chatFailed(w, r, "allowlist", err)

		return
	}

	if !listed[id] {
		s.flash(r, Flash{Kind: "warn", Text: "That chat is not on the allowlist."})
		http.Redirect(w, r, target, http.StatusSeeOther)

		return
	}

	if err := s.deps.Admin.SetAllowlist(r.Context(), id, false, adminID(r)); err != nil {
		s.chatFailed(w, r, "allowlist", err)

		return
	}

	s.logger.Info("web allowlist chat removed", "chat_id", id)
	s.flash(r, Flash{Kind: "ok", Text: "Removed from the allowlist."})
	http.Redirect(w, r, target, http.StatusSeeOther)
}
