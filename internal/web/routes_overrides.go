package web

import (
	"fmt"
	"net/http"
	"slices"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// overrideCellRunes bounds the value shown in an overview cell.
const overrideCellRunes = 40

// overrideColumn is one setting or prompt some chat deviates in.
type overrideColumn struct {
	Key   string
	Label string
	// Prompt marks a prompt column, as against a setting.
	Prompt bool
}

// overrideCell is where a chat deviates. A cell the chat does not deviate in
// stays empty (Set is false).
type overrideCell struct {
	Set  bool
	Text string
	Href string
	// Inactive marks a setting that has no effect in this deployment: it has
	// no field on the settings form, so the cell links to the chat instead.
	Inactive bool
}

// overrideRow is one chat with its cells, one per column.
type overrideRow struct {
	Name  string
	Href  string
	Cells []overrideCell
}

// overridesData is the data of overrides.html.
type overridesData struct {
	Columns []overrideColumn
	Rows    []overrideRow
	// Chats is how many chats the bot knows, Deviating how many of them
	// deviate from the global values.
	Chats, Deviating int
}

// handleOverrides lists, for every chat of the catalog, where it deviates
// from the global settings and prompts. Only settings and prompts that at
// least one chat overrides get a column, and a cell exists only where the
// chat deviates.
func (s *Server) handleOverrides(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	admin := s.deps.Admin

	chats, err := admin.ChatList(ctx)
	if err != nil {
		s.chatFailed(w, r, "overrides", err)

		return
	}

	global, err := admin.Store().GetGlobalSettings(ctx)
	if err != nil {
		s.chatFailed(w, r, "overrides", err)

		return
	}

	type chatState struct {
		name  string
		id    int64
		cells map[string]overrideCell
	}

	var states []chatState

	used := map[string]overrideColumn{}

	for _, chat := range chats {
		view, err := admin.EffectiveChatConfig(ctx, chat.ChatID)
		if err != nil {
			s.chatFailed(w, r, "overrides", err)

			return
		}

		overview, err := admin.PromptOverview(ctx, chat.ChatID)
		if err != nil {
			s.chatFailed(w, r, "overrides", err)

			return
		}

		cells := map[string]overrideCell{}

		for _, f := range view.Fields {
			if !f.Overridden {
				continue
			}

			if f.Spec.Name == string(instructionsFeature) {
				key := "prompt:" + string(instructionsFeature)
				used[key] = overrideColumn{Key: key, Label: adminconfig.PromptFeatureLabel(instructionsFeature), Prompt: true}
				cells[key] = overrideCell{Set: true, Text: "own text", Href: chatHref(chat.ChatID, "/prompts/"+string(instructionsFeature))}

				continue
			}

			key := "setting:" + f.Spec.Name
			used[key] = overrideColumn{Key: key, Label: f.Spec.Label}
			cell := overrideCell{Set: true, Text: truncateRunes(adminconfig.DisplayValue(f.Spec, f.Effective), overrideCellRunes)}

			if s.deps.Deployment.FieldHidden(f.Spec.Name, false, global) {
				cell.Inactive, cell.Href = true, chatHref(chat.ChatID, "")
			} else {
				cell.Href = chatHref(chat.ChatID, "/settings") + "#" + fieldAnchor(f.Spec.Name)
			}

			cells[key] = cell
		}

		for _, status := range overview {
			if !status.HasChatStored {
				continue
			}

			key := "prompt:" + string(status.Feature)
			used[key] = overrideColumn{Key: key, Label: adminconfig.PromptFeatureLabel(status.Feature), Prompt: true}
			cells[key] = overrideCell{Set: true, Text: "own text", Href: chatHref(chat.ChatID, "/prompts/"+string(status.Feature))}
		}

		if len(cells) > 0 {
			states = append(states, chatState{name: chatEntryName(chat), id: chat.ChatID, cells: cells})
		}
	}

	data := overridesData{Chats: len(chats), Deviating: len(states)}

	// Settings in catalogue order, then the prompts.
	for _, spec := range adminconfig.ChatFieldSpecs() {
		if col, ok := used["setting:"+spec.Name]; ok {
			data.Columns = append(data.Columns, col)
		}
	}

	for _, feature := range append(slices.Clone(admin.PromptFeatures()), instructionsFeature) {
		if col, ok := used["prompt:"+string(feature)]; ok {
			data.Columns = append(data.Columns, col)
		}
	}

	for _, st := range states {
		row := overrideRow{Name: st.name, Href: chatHref(st.id, "")}
		for _, col := range data.Columns {
			row.Cells = append(row.Cells, st.cells[col.Key])
		}

		data.Rows = append(data.Rows, row)
	}

	s.page(w, r, "overrides", data)
}

// truncateRunes shortens text to at most n runes, marking the cut.
func truncateRunes(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}

	return fmt.Sprintf("%s…", string(runes[:n-1]))
}
