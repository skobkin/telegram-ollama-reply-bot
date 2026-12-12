package stats

import (
	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
)

// Thresholds are the gates of one interaction profile, drawn as markers on
// its score histograms. They are the profile's CURRENT values: historical
// presets are not reconstructible, and the pages say so.
type Thresholds struct {
	AllowReact, AllowReply bool
	// React and Reply are the inclusive base-score gates.
	React, Reply float64
	// MaxIntrusion is the hard veto: an intrusion score at or above it
	// forces Ignore.
	MaxIntrusion float64
	// ReactSuitability and ReplySuitability are the inclusive minimums of
	// the action-suitability scores.
	ReactSuitability, ReplySuitability float64
}

// ThresholdFunc looks up a profile's thresholds by its settings ID. It
// reports false for an unknown or disabled profile, which gets no markers.
type ThresholdFunc func(profile string) (Thresholds, bool)

// ProfileLookup resolves a built-in or custom profile (the interactivity
// catalog's Lookup).
type ProfileLookup func(adminconfig.InteractionProfile) (interactivity.Profile, bool)

// BuiltinThresholds reads the thresholds of the built-in profiles from the
// interactivity engine, so the markers can never drift from the policy.
func BuiltinThresholds(profile string) (Thresholds, bool) {
	return ThresholdsFrom(nil)(profile)
}

// ThresholdsFrom reads thresholds through lookup, so custom profiles get
// their markers too and a deleted one gets none. A nil lookup serves the
// built-ins only.
func ThresholdsFrom(lookup ProfileLookup) ThresholdFunc {
	if lookup == nil {
		lookup = interactivity.ProfileByID
	}

	return func(profile string) (Thresholds, bool) {
		return thresholdsOf(lookup, profile)
	}
}

func thresholdsOf(lookup ProfileLookup, profile string) (Thresholds, bool) {
	p, ok := lookup(adminconfig.InteractionProfile(profile))
	if !ok || !p.Enabled {
		return Thresholds{}, false
	}

	return Thresholds{
		AllowReact: p.AllowReact, AllowReply: p.AllowReply,
		React: p.ReactionThreshold, Reply: p.ReplyThreshold,
		MaxIntrusion:     p.MaxIntrusion,
		ReactSuitability: p.ReactionSuitabilityMin, ReplySuitability: p.ReplySuitabilityMin,
	}, true
}
