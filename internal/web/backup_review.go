package web

import (
	"fmt"
	"sort"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// maxReviewValue bounds a value shown on the review: a setting can hold a few
// thousand characters (decision instructions), and a table cell should not.
const maxReviewValue = 300

// backupSettingRow is one setting of the review: its old and new value as the
// settings pages show them.
type backupSettingRow struct {
	Label string
	Old   string
	New   string
	// Note says why the row is there when the value alone does not: a field
	// the file does not mention is reset to its default.
	Note string
}

// backupChatBlock is the changed overrides of one chat.
type backupChatBlock struct {
	Name string
	Rows []backupSettingRow
}

// backupPromptRow is one prompt that is added, changed or removed.
type backupPromptRow struct {
	Scope   string
	Prompt  string
	Change  string
	Lines   string
	Removed bool
	// Fallback says what applies after a removal.
	Fallback string
}

// backupReviewData is the data of backup_review.html.
type backupReviewData struct {
	// Token confirms this import; Encrypted and Stale describe the file and
	// the review. They are set by the handler.
	Token     string
	Encrypted bool
	// Stale marks a review recomputed because the configuration changed
	// after the earlier one.
	Stale bool

	ExportedAt string
	AppVersion string

	// ChangeCount is the number of items the import changes; zero means the
	// file matches the current configuration.
	ChangeCount int

	Global  []backupSettingRow
	Chats   []backupChatBlock
	Prompts []backupPromptRow
	// Policy is "old → new" when the access policy changes.
	PolicyOld, PolicyNew string
	AllowlistAdded       []string
	AllowlistRemoved     []string
	// RemovedChats are the chats that lose every override.
	RemovedChats []string
	// Unavailable lists values the file sets that this deployment cannot use.
	Unavailable []string
}

func clipReviewValue(value string) string {
	runes := []rune(value)
	if len(runes) <= maxReviewValue {
		return value
	}

	return string(runes[:maxReviewValue]) + "…"
}

func specsByName(specs []adminconfig.FieldSpec) map[string]adminconfig.FieldSpec {
	byName := make(map[string]adminconfig.FieldSpec, len(specs))
	for _, spec := range specs {
		byName[spec.Name] = spec
	}

	return byName
}

// newBackupReview lays out the review of replacing current with incoming.
func newBackupReview(incoming, current adminconfig.Snapshot, changes []adminconfig.SnapshotChange, names map[int64]string, deployment adminconfig.Deployment) backupReviewData {
	view := backupReviewData{
		AppVersion:  incoming.AppVersion,
		ChangeCount: len(changes),
	}

	if !incoming.ExportedAt.IsZero() {
		view.ExportedAt = incoming.ExportedAt.UTC().Format("2006-01-02 15:04:05 UTC")
	}

	globalSpecs, chatSpecs := specsByName(adminconfig.GlobalFieldSpecs()), specsByName(adminconfig.ChatFieldSpecs())
	chatBlocks := map[int64]*backupChatBlock{}

	var chatOrder []int64

	for _, change := range changes {
		switch change.Section {
		case adminconfig.SectionGlobal:
			view.Global = append(view.Global, globalReviewRow(globalSpecs[change.Name], change))
		case adminconfig.SectionChat:
			block, ok := chatBlocks[change.ChatID]
			if !ok {
				block = &backupChatBlock{Name: chatLabel(names, change.ChatID)}
				chatBlocks[change.ChatID], chatOrder = block, append(chatOrder, change.ChatID)
			}

			block.Rows = append(block.Rows, chatReviewRow(chatSpecs[change.Name], change))
		case adminconfig.SectionPrompt:
			view.Prompts = append(view.Prompts, promptReviewRow(change, names))
		case adminconfig.SectionPolicy:
			view.PolicyOld, view.PolicyNew = change.Before, change.After
		case adminconfig.SectionAllowlist:
			if change.Kind == adminconfig.ChangeAdded {
				view.AllowlistAdded = append(view.AllowlistAdded, chatLabel(names, change.ChatID))
			} else {
				view.AllowlistRemoved = append(view.AllowlistRemoved, chatLabel(names, change.ChatID))
			}
		}
	}

	for _, id := range chatOrder {
		view.Chats = append(view.Chats, *chatBlocks[id])
	}

	view.RemovedChats = removedChats(current, incoming, names)
	view.Unavailable = unavailableOptions(incoming, names, deployment)

	return view
}

func globalReviewRow(spec adminconfig.FieldSpec, change adminconfig.SnapshotChange) backupSettingRow {
	row := backupSettingRow{
		Label: spec.Label,
		Old:   clipReviewValue(adminconfig.DisplayValue(spec, change.Before)),
		New:   clipReviewValue(adminconfig.DisplayValue(spec, change.After)),
	}

	if change.Kind == adminconfig.ChangeReset {
		row.Note = "not in the file: reset to the default"
	}

	return row
}

func chatReviewRow(spec adminconfig.FieldSpec, change adminconfig.SnapshotChange) backupSettingRow {
	const inherits = "inherits the global value"

	row := backupSettingRow{
		Label: spec.Label,
		Old:   clipReviewValue(adminconfig.DisplayValue(spec, change.Before)),
		New:   clipReviewValue(adminconfig.DisplayValue(spec, change.After)),
	}

	switch change.Kind {
	case adminconfig.ChangeAdded:
		row.Old = inherits
	case adminconfig.ChangeRemoved:
		row.New, row.Note = inherits, "override removed"
	}

	return row
}

func promptReviewRow(change adminconfig.SnapshotChange, names map[int64]string) backupPromptRow {
	row := backupPromptRow{
		Scope:  "Global",
		Prompt: adminconfig.PromptFeatureLabel(adminconfig.PromptFeature(change.Name)),
	}

	fallback := "the built-in prompt"

	if change.ChatID != 0 {
		row.Scope, fallback = chatLabel(names, change.ChatID), "the global prompt"
	}

	switch change.Kind {
	case adminconfig.ChangeAdded:
		row.Change, row.Lines = "added", fmt.Sprintf("%d lines", change.AfterLines)
	case adminconfig.ChangeRemoved:
		row.Change, row.Lines, row.Removed = "removed", fmt.Sprintf("%d lines", change.BeforeLines), true
		row.Fallback = "falls back to " + fallback
	default:
		row.Change, row.Lines = "changed", fmt.Sprintf("%d → %d lines", change.BeforeLines, change.AfterLines)
	}

	return row
}

// removedChats lists the chats that have overrides now and none in the file.
func removedChats(current, incoming adminconfig.Snapshot, names map[int64]string) []string {
	kept := map[int64]bool{}

	for _, chat := range incoming.Chats {
		if len(chat.Settings) > 0 {
			kept[chat.ChatID] = true
		}
	}

	var ids []int64

	for _, chat := range current.Chats {
		if len(chat.Settings) > 0 && !kept[chat.ChatID] {
			ids = append(ids, chat.ChatID)
		}
	}

	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		labels = append(labels, chatLabel(names, id))
	}

	return labels
}

// unavailableOptions lists the options the file selects that this deployment
// cannot use (a search provider without an API key): they are imported as
// they are, and the settings pages mark them.
func unavailableOptions(incoming adminconfig.Snapshot, names map[int64]string, deployment adminconfig.Deployment) []string {
	if len(deployment.Unavailable) == 0 {
		return nil
	}

	var lines []string

	check := func(scope string, specs []adminconfig.FieldSpec, values map[string]string) {
		for _, spec := range specs {
			value, ok := values[spec.Name]
			if !ok {
				continue
			}

			options := []string{value}
			if spec.Kind == adminconfig.KindList {
				options = strings.Split(value, ",")
			}

			for _, option := range options {
				option = strings.TrimSpace(option)
				if reason, unavailable := deployment.UnavailableReason(spec.Name, option); unavailable {
					lines = append(lines, fmt.Sprintf("%s%s: %s — %s", scope, spec.Label, spec.EnumLabel(option), reason))
				}
			}
		}
	}

	check("", adminconfig.GlobalFieldSpecs(), incoming.Global)

	for _, chat := range incoming.Chats {
		check(chatLabel(names, chat.ChatID)+", ", adminconfig.ChatFieldSpecs(), chat.Settings)
	}

	return lines
}
