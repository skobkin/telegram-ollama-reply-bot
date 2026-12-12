package web

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// profileCoefficient describes one number of a profile as the editor shows it.
// Key is the form field name.
type profileCoefficient struct {
	Key   string
	Label string
	Help  string
}

const (
	keyReactionThreshold = "reaction_threshold"
	keyReplyThreshold    = "reply_threshold"
	keyRelevanceWeight   = "relevance_weight"
)

// profileCoefficients are the editor's numbers in display order. The
// contribution weight is not among them: it is always 1 minus the relevance
// weight.
var profileCoefficients = []profileCoefficient{
	{keyReactionThreshold, "Reaction threshold", "The base score from which the bot may react."},
	{keyReplyThreshold, "Reply threshold", "The base score from which the bot may reply."},
	{keyRelevanceWeight, "Relevance weight", "How much the message's relevance counts in the base score; the rest is the contribution weight."},
	{"intrusion_penalty", "Intrusion penalty", "How strongly the chance of intruding lowers the base score."},
	{"reaction_suitability_min", "Reaction suitability minimum", "A reaction needs at least this suitability."},
	{"reply_suitability_min", "Reply suitability minimum", "A reply needs at least this suitability."},
	{"max_intrusion", "Maximum intrusion", "At or above this chance of intruding the bot stays silent, whatever the score."},
}

// formatCoefficient writes a number as short as it reads back exactly.
func formatCoefficient(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// coefficientOf reads a coefficient of a stored profile by its form key.
func coefficientOf(p adminconfig.CustomProfile, key string) float64 {
	switch key {
	case keyReactionThreshold:
		return p.ReactionThreshold
	case keyReplyThreshold:
		return p.ReplyThreshold
	case keyRelevanceWeight:
		return p.RelevanceWeight
	case "intrusion_penalty":
		return p.IntrusionPenalty
	case "reaction_suitability_min":
		return p.ReactionSuitabilityMin
	case "reply_suitability_min":
		return p.ReplySuitabilityMin
	default:
		return p.MaxIntrusion
	}
}

// setCoefficient writes a coefficient of a profile by its form key.
func setCoefficient(p *adminconfig.CustomProfile, key string, v float64) {
	switch key {
	case keyReactionThreshold:
		p.ReactionThreshold = v
	case keyReplyThreshold:
		p.ReplyThreshold = v
	case keyRelevanceWeight:
		p.RelevanceWeight = v
	case "intrusion_penalty":
		p.IntrusionPenalty = v
	case "reaction_suitability_min":
		p.ReactionSuitabilityMin = v
	case "reply_suitability_min":
		p.ReplySuitabilityMin = v
	default:
		p.MaxIntrusion = v
	}
}

// profileForm is the editor's input as submitted: the text of every number is
// kept as typed, so a refused save shows what the administrator entered.
type profileForm struct {
	Name       string
	AllowReact bool
	AllowReply bool
	Values     map[string]string
}

// formOfProfile is the form a stored profile fills in.
func formOfProfile(p adminconfig.CustomProfile) profileForm {
	form := profileForm{Name: p.Name, AllowReact: p.AllowReact, AllowReply: p.AllowReply, Values: map[string]string{}}
	for _, c := range profileCoefficients {
		form.Values[c.Key] = formatCoefficient(coefficientOf(p, c.Key))
	}

	return form
}

// readProfileForm reads the submitted editor form.
func readProfileForm(get func(string) string) profileForm {
	form := profileForm{
		Name:       get("name"),
		AllowReact: get("allow_react") == "1",
		AllowReply: get("allow_reply") == "1",
		Values:     map[string]string{},
	}
	for _, c := range profileCoefficients {
		form.Values[c.Key] = get(c.Key)
	}

	return form
}

// apply returns base with the submitted content, and the problems with the
// numbers. The contribution weight follows the relevance weight; it is only
// recomputed when the relevance changed, so a save that changes nothing
// writes nothing.
func (f profileForm) apply(base adminconfig.CustomProfile) (adminconfig.CustomProfile, []string) {
	out := base
	out.Name = f.Name
	out.AllowReact = f.AllowReact
	out.AllowReply = f.AllowReply

	var problems []string

	for _, c := range profileCoefficients {
		v, err := strconv.ParseFloat(strings.TrimSpace(f.Values[c.Key]), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
			problems = append(problems, c.Label+" must be a number from 0 to 1.")

			continue
		}

		setCoefficient(&out, c.Key, v)
	}

	if out.RelevanceWeight != base.RelevanceWeight {
		// Rounded so that 1 - 0.45 is the 0.55 an administrator would type.
		out.ContributionWeight = math.Round((1-out.RelevanceWeight)*1e9) / 1e9
	}

	return out, problems
}

// number reads a form value as a number, or falls back when it is not one.
func (f profileForm) number(key string, fallback float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(f.Values[key]), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}

	return math.Min(1, math.Max(0, v))
}

// contribution is the contribution weight the form implies, as text.
func (f profileForm) contribution(fallback float64) string {
	return formatCoefficient(math.Round((1-f.number(keyRelevanceWeight, 1-fallback))*1e9) / 1e9)
}

// profileProblem words an error of the profile service for the page: the
// "invalid profile: " prefix goes, the first letter is capitalized.
func profileProblem(err error) string {
	text := strings.TrimPrefix(err.Error(), adminconfig.ErrInvalidProfile.Error()+": ")
	if text == "" {
		return "The profile is not valid."
	}

	runes := []rune(text)
	runes[0] = unicode.ToUpper(runes[0])

	return string(runes) + "."
}

// bandScale is the width of the band bar's coordinate system.
const bandScale = 1000

// bandSegment is one band of the bar: Key is "ignore", "react" or "reply".
type bandSegment struct {
	Key   string
	X     int
	Width int
}

// bandHandle is a threshold's marker on the bar. Off hides it (the action is
// not allowed).
type bandHandle struct {
	Field string
	X     int
	Off   bool
	// HitX and HitWidth are the wider, invisible area that catches a drag.
	HitX, HitWidth int
}

// handleHitWidth is the width of a handle's drag area, in bar units.
const handleHitWidth = 48

// bandsView is the server-rendered band bar of a profile: where the base
// score leads to ignoring, reacting and replying.
type bandsView struct {
	Segments []bandSegment
	Handles  []bandHandle
	// Summary is the bands in words; Label is the bar's accessible name.
	Summary string
	Label   string
	// Editable adds the hook app.js turns into draggable handles.
	Editable bool
}

// bandsOf lays out the bands for the thresholds. A threshold of an action that
// is not allowed does not count; the reply band wins where both would apply,
// as in the policy.
func bandsOf(allowReact, allowReply bool, react, reply float64, editable bool) bandsView {
	at := func(v float64) int { return int(math.Round(math.Min(1, math.Max(0, v)) * bandScale)) }

	ignoreEnd, reactEnd := 1.0, 1.0
	if allowReact {
		ignoreEnd = react
	}

	if allowReply {
		ignoreEnd = math.Min(ignoreEnd, reply)
		reactEnd = reply
	}

	width := func(from, to float64) int { return max(0, at(to)-at(from)) }

	view := bandsView{
		Editable: editable,
		Segments: []bandSegment{
			{Key: "ignore", X: 0, Width: at(ignoreEnd)},
			{Key: "react", X: at(react), Width: 0},
			{Key: "reply", X: at(reply), Width: 0},
		},
		Handles: []bandHandle{
			{Field: keyReactionThreshold, X: at(react), Off: !allowReact},
			{Field: keyReplyThreshold, X: at(reply), Off: !allowReply},
		},
	}
	for i := range view.Handles {
		view.Handles[i].HitX, view.Handles[i].HitWidth = view.Handles[i].X-handleHitWidth/2, handleHitWidth
	}

	if allowReact {
		view.Segments[1].Width = width(react, reactEnd)
	}

	if allowReply {
		view.Segments[2].Width = width(reply, 1)
	}

	view.Summary = bandSummary(allowReact, allowReply, react, reply, ignoreEnd)
	view.Label = "Base score bands from 0 to 1. " + view.Summary

	return view
}

// bandSummary says the bands in words. The same text is built by app.js when
// the numbers are edited.
func bandSummary(allowReact, allowReply bool, react, reply, ignoreEnd float64) string {
	if !allowReact && !allowReply {
		return "Never acts: reactions and replies are both off."
	}

	parts := []string{"Ignore below " + formatCoefficient(ignoreEnd)}

	if allowReact {
		text := "React from " + formatCoefficient(react)
		if allowReply {
			text += " to below " + formatCoefficient(reply)
		}

		parts = append(parts, text)
	}

	if allowReply {
		parts = append(parts, "Reply from "+formatCoefficient(reply))
	}

	return strings.Join(parts, ". ") + "."
}

// quotedName is a profile name set off in a sentence.
func quotedName(name string) string { return fmt.Sprintf("“%s”", name) }
