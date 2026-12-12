package web

import (
	"context"
	"fmt"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// statusRow is one labelled value of the status page.
type statusRow struct {
	Label string
	Value string
	// Href, when set, links the value to where it is changed.
	Href string
}

// statusProvider is one web search provider: whether the admin selected it,
// in which place of the fallback order, and why it cannot be used.
type statusProvider struct {
	Label string
	// Position is the 1-based place in the selected order, 0 when the
	// provider is not selected.
	Position int
	// Unavailable is why the deployment cannot use the provider; empty when
	// it can.
	Unavailable string
}

// statusSearch is the web search state.
type statusSearch struct {
	// NoProvider is set when the deployment has no search provider at all
	// (no API key in the environment), so the settings are hidden.
	NoProvider bool
	// Enabled is the worded state ("On"/"Off"); IsEnabled the same as a flag.
	Enabled   string
	IsEnabled bool
	Providers []statusProvider
}

// selected counts the providers the admin put in the order; usable counts the
// ones the deployment can use; working counts the ones that are both.
func (s statusSearch) selected() (selected, usable, working int) {
	for _, p := range s.Providers {
		if p.Position > 0 {
			selected++
		}

		if p.Unavailable == "" {
			usable++

			if p.Position > 0 {
				working++
			}
		}
	}

	return selected, usable, working
}

// statusImages is the image recognition and generation state.
type statusImages struct {
	// Recognizer is the worded recognizer state.
	Recognizer string
	// Shortfall is set when the processing timeout is too short for image
	// generation; it is the sentence before the link to the setting.
	Shortfall string
}

// statusView is the status page's data: build and uptime, the selected
// models, search and recognizer state, the global-settings warnings, unread
// environment variables by name and the access policy. Counters and states
// only: no chat, user or message data.
type statusView struct {
	AppName string
	Version string
	// Uptime is empty when the start time is unknown.
	Uptime string

	// HasSettings is false when no settings service is wired in or the
	// settings could not be read; the blocks that read them are then left
	// out.
	HasSettings bool
	// SettingsUnreadable is set when reading the settings failed.
	SettingsUnreadable bool
	// Models are the text model settings; ImageModels the image recognition
	// and generation model settings (shown in the Images card).
	Models      []statusRow
	ImageModels []statusRow
	Images      statusImages
	Search      statusSearch
	// Warnings are the shared global-settings warning sentences.
	Warnings []string

	AccessPolicy   string
	AllowlistCount string
	AllowlistSize  int

	// UnreadEnv lists names only.
	UnreadEnv []string

	// Tiles is the summary strip, in order; a tile is present only when its
	// data exists.
	Tiles []statusTile

	// Live is the history and alerts block; nil when no provider is wired.
	Live *statusLive
}

// WarningCount is the number of entries of the warning banner: the global
// settings warnings plus the image generation deadline shortfall.
func (v statusView) WarningCount() int {
	n := len(v.Warnings)
	if v.Images.Shortfall != "" {
		n++
	}

	return n
}

// The model settings the page shows, in order: the text models in the Models
// card, the image models in the Images card. Each is in exactly one card.
var (
	statusTextModelFields  = []string{"chat_model", "summarize_model", "systemone_model"}
	statusImageModelFields = []string{"image_recognition_model", "image_generation_model"}
)

// buildStatusView reads the current state for the status page.
func (s *Server) buildStatusView(ctx context.Context) statusView {
	view := statusView{
		AppName:   s.deps.BuildInfo.AppName,
		Version:   s.deps.BuildInfo.Version,
		UnreadEnv: envNames(s.deps.UnreadEnv),
		Live:      s.buildStatusLive(ctx),
	}

	if !s.deps.StartedAt.IsZero() {
		view.Uptime = formatUptime(s.now().Sub(s.deps.StartedAt))
	}

	if s.deps.Admin == nil {
		view.Tiles = view.buildTiles()

		return view
	}

	settings, summary, err := s.readStatusSettings(ctx)
	if err != nil {
		// The page still shows what needs no settings; the error is logged,
		// never shown.
		s.logger.Error("web status page could not read settings", "error", err)
		view.SettingsUnreadable = true
		view.Tiles = view.buildTiles()

		return view
	}

	deployment := s.deps.Deployment

	view.HasSettings = true
	view.Models = statusModels(settings, deployment, statusTextModelFields)
	view.ImageModels = statusModels(settings, deployment, statusImageModelFields)
	view.Images = statusImagesState(settings, deployment)
	view.Search = statusSearchState(settings, deployment)
	view.Warnings = adminconfig.GlobalWarnings(settings, deployment)
	view.AccessPolicy = accessPolicyLabel(summary.Policy)
	view.AllowlistCount = pluralChats(summary.AllowlistCount)
	view.AllowlistSize = summary.AllowlistCount
	view.Tiles = view.buildTiles()

	return view
}

func (s *Server) readStatusSettings(ctx context.Context) (adminconfig.GlobalSettings, adminconfig.AccessSummary, error) {
	settings, err := s.deps.Admin.Store().GetGlobalSettings(ctx)
	if err != nil {
		return adminconfig.GlobalSettings{}, adminconfig.AccessSummary{}, fmt.Errorf("read global settings: %w", err)
	}

	summary, err := s.deps.Admin.AccessSummary(ctx)
	if err != nil {
		return adminconfig.GlobalSettings{}, adminconfig.AccessSummary{}, fmt.Errorf("read access summary: %w", err)
	}

	return settings, summary, nil
}

// statusImagesState words the recognizer state and the generation deadline
// shortfall for the web page, from the structured facts.
func statusImagesState(settings adminconfig.GlobalSettings, deployment adminconfig.Deployment) statusImages {
	var images statusImages

	state := deployment.RecognizerState(settings)

	switch {
	case state.Unavailable:
		images.Recognizer = fmt.Sprintf("%s is selected, but %s: image recognition is off.", state.Label, state.UnavailableReason)
	case !state.OpenAICompat:
		images.Recognizer = state.Label
	default:
		model := "no model selected"

		switch {
		case state.ModelFromChat:
			model = "model " + state.Model + " (the chat model)"
		case state.Model != "":
			model = "model " + state.Model
		}

		images.Recognizer = fmt.Sprintf("%s, %s, %s", state.Label, state.Endpoint, model)
	}

	if shortfall, short := deployment.ImageGenerationShortfall(settings); short {
		images.Shortfall = fmt.Sprintf(
			"Processing timeout %s is shorter than %s, the generation timeout plus time for the replies around it: image requests may be declined.",
			adminconfig.FormatDuration(shortfall.ProcessingTimeout), adminconfig.FormatDuration(shortfall.Recommended))
	}

	return images
}

func statusModels(settings adminconfig.GlobalSettings, deployment adminconfig.Deployment, fields []string) []statusRow {
	specs := make(map[string]adminconfig.FieldSpec)
	for _, spec := range adminconfig.GlobalFieldSpecs() {
		specs[spec.Name] = spec
	}

	rows := make([]statusRow, 0, len(fields))

	for _, field := range fields {
		if deployment.FieldHidden(field, true, settings) {
			continue
		}

		spec := specs[field]
		rows = append(rows, statusRow{
			Label: spec.Label,
			Value: adminconfig.DisplayValue(spec, adminconfig.GlobalFieldValue(settings, field)),
			Href:  "/global/settings#" + fieldAnchor(field),
		})
	}

	return rows
}

func statusSearchState(settings adminconfig.GlobalSettings, deployment adminconfig.Deployment) statusSearch {
	if deployment.HideWebSearch {
		return statusSearch{NoProvider: true}
	}

	var enabledSpec adminconfig.FieldSpec

	for _, spec := range adminconfig.GlobalFieldSpecs() {
		if spec.Name == "web_search_enabled" {
			enabledSpec = spec
		}
	}

	state := statusSearch{
		Enabled:   adminconfig.DisplayValue(enabledSpec, adminconfig.GlobalFieldValue(settings, "web_search_enabled")),
		IsEnabled: settings.WebSearchEnabled,
	}

	selected := settings.RuntimeOrDefault().SearchProviders

	for _, option := range adminconfig.SearchProviderEnumOptions() {
		provider := statusProvider{Label: option.Label}

		for i, name := range selected {
			if name == option.Value {
				provider.Position = i + 1

				break
			}
		}

		if reason, unavailable := deployment.UnavailableReason("search_providers", option.Value); unavailable {
			provider.Unavailable = reason
		}

		state.Providers = append(state.Providers, provider)
	}

	return state
}

// envNames reduces entries to variable names, so that a value can never reach
// the page even if a caller passes NAME=value pairs.
func envNames(entries []string) []string {
	names := make([]string, 0, len(entries))

	for _, entry := range entries {
		name, _, _ := strings.Cut(entry, "=")
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}

	return names
}

func accessPolicyLabel(policy adminconfig.AccessPolicy) string {
	switch policy {
	case adminconfig.AccessPolicyAllowAll:
		return "Allow all"
	case adminconfig.AccessPolicyAllowlist:
		return "Allowlist"
	default:
		return string(policy)
	}
}

func pluralChats(n int) string {
	if n == 1 {
		return "1 chat"
	}

	return fmt.Sprintf("%d chats", n)
}

// formatUptime renders an uptime as days, hours and minutes, leaving out
// zero parts: "1d 2h 5m", "3h 20m", "2d".
func formatUptime(d time.Duration) string {
	if d < time.Minute {
		return "less than a minute"
	}

	days := int(d / (24 * time.Hour))
	hours := int(d % (24 * time.Hour) / time.Hour)
	minutes := int(d % time.Hour / time.Minute)

	var parts []string

	for _, p := range []struct {
		n    int
		unit string
	}{{days, "d"}, {hours, "h"}, {minutes, "m"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d%s", p.n, p.unit))
		}
	}

	return strings.Join(parts, " ")
}
