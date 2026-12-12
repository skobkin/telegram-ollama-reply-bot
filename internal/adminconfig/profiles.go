package adminconfig

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Named custom interaction profiles (#163). A custom profile is durable
// operator-managed configuration (SQLite table interaction_profiles, edited in
// the web admin): the settings refer to it by its ID in the same columns that
// hold a built-in profile. The decision engine builds its policy from the
// stored coefficients (internal/interactivity.Catalog); this package owns the
// record, the identifier and the write rules.

// CustomProfileIDPrefix starts the ID of every custom profile.
const CustomProfileIDPrefix = "custom:"

// customProfileIDHexLen is the number of hex digits after the prefix.
const customProfileIDHexLen = 8

// Name limits of a custom profile.
const (
	MinProfileNameLength = 1
	MaxProfileNameLength = 40
)

// Typed profile errors. Callers match them with errors.Is / errors.As.
var (
	// ErrProfileStale reports that the profile changed since the caller read
	// its revision; nothing was written.
	ErrProfileStale = errors.New("profile changed since it was read")
	// ErrProfileNameTaken reports that another profile (custom, or a built-in
	// one by its name or ID) already uses the name, compared case-insensitively.
	ErrProfileNameTaken = errors.New("profile name is already taken")
	// ErrProfileNotFound reports that no custom profile has the ID. Built-in
	// profiles are never found here: they cannot be written.
	ErrProfileNotFound = errors.New("custom profile not found")
	// ErrInvalidProfile marks a profile that fails validation.
	ErrInvalidProfile = errors.New("invalid profile")
)

// ErrProfileReferenced refuses to delete a profile that settings still use. It
// lists where: the global default and/or the chats overriding it.
type ErrProfileReferenced struct {
	// Global is true when the global default profile is the profile.
	Global bool
	// ChatIDs are the chats whose override is the profile, in ascending order.
	ChatIDs []int64
}

func (e ErrProfileReferenced) Error() string {
	switch {
	case e.Global && len(e.ChatIDs) > 0:
		return fmt.Sprintf("profile is the global default and used by %d chats", len(e.ChatIDs))
	case e.Global:
		return "profile is the global default"
	default:
		return fmt.Sprintf("profile is used by %d chats", len(e.ChatIDs))
	}
}

// CustomProfile is one named custom interaction profile as stored. A profile
// with both actions off is non-interactive (the engine treats it as disabled).
type CustomProfile struct {
	// ID is custom:<8 lowercase hex>, assigned at creation, never reused.
	ID InteractionProfile
	// Name is the admin-facing name: unique case-insensitively.
	Name string
	// AllowReact and AllowReply enable the two actions.
	AllowReact bool
	AllowReply bool
	// The coefficients keep the meaning they have in the built-in profiles
	// (internal/interactivity.Profile).
	ReactionThreshold      float64
	ReplyThreshold         float64
	RelevanceWeight        float64
	ContributionWeight     float64
	IntrusionPenalty       float64
	ReactionSuitabilityMin float64
	ReplySuitabilityMin    float64
	MaxIntrusion           float64
	// Revision is the optimistic-concurrency guard: 1 at creation, plus one
	// for every committed update.
	Revision  int64
	CreatedAt time.Time
	UpdatedAt time.Time
	// UpdatedBy is the administrator who made the last change.
	UpdatedBy int64
}

// IsCustomProfileID reports whether the identifier has the custom profile
// shape (custom: and eight lowercase hex digits). It says nothing about
// whether such a profile exists.
func IsCustomProfileID(id InteractionProfile) bool {
	hexPart, found := strings.CutPrefix(string(id), CustomProfileIDPrefix)
	if !found || len(hexPart) != customProfileIDHexLen {
		return false
	}
	for _, r := range hexPart {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}

	return true
}

// NewCustomProfileID returns a random custom profile identifier.
func NewCustomProfileID() (InteractionProfile, error) {
	var raw [customProfileIDHexLen / 2]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate profile id: %w", err)
	}

	return InteractionProfile(CustomProfileIDPrefix + hex.EncodeToString(raw[:])), nil
}

// ValidateProfileName checks a (trimmed) custom profile name: 1 to 40
// characters, no control characters, and not a built-in profile's display name
// or ID (compared case-insensitively). Uniqueness among the custom profiles is
// enforced where the catalog is read.
func ValidateProfileName(name string) error {
	if name != strings.TrimSpace(name) {
		return fmt.Errorf("%w: name must not start or end with whitespace", ErrInvalidProfile)
	}
	if count := utf8.RuneCountInString(name); count < MinProfileNameLength || count > MaxProfileNameLength {
		return fmt.Errorf("%w: name must be %d to %d characters", ErrInvalidProfile, MinProfileNameLength, MaxProfileNameLength)
	}
	if !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%w: name must not contain control characters", ErrInvalidProfile)
	}
	if IsBuiltinProfileName(name) {
		return ErrProfileNameTaken
	}

	return nil
}

// IsBuiltinProfileName reports whether the name equals, ignoring case, the
// display name or the ID of a built-in profile.
func IsBuiltinProfileName(name string) bool {
	for _, builtin := range InteractionProfiles() {
		if strings.EqualFold(name, string(builtin)) || strings.EqualFold(name, InteractionProfileLabel(builtin)) {
			return true
		}
	}

	return false
}

// Validate enforces the data invariants of a custom profile: a valid name,
// every coefficient finite and within [0,1], weights summing to 1, and an
// ordered threshold pair. They are the rules of interactivity.ValidateProfile
// (a test keeps the two in step) so a stored profile always builds a valid
// engine profile.
func (p CustomProfile) Validate() error {
	if err := ValidateProfileName(p.Name); err != nil {
		return err
	}

	for _, check := range []struct {
		name  string
		value float64
	}{
		{"reaction_threshold", p.ReactionThreshold},
		{"reply_threshold", p.ReplyThreshold},
		{"relevance_weight", p.RelevanceWeight},
		{"contribution_weight", p.ContributionWeight},
		{"intrusion_penalty", p.IntrusionPenalty},
		{"reaction_suitability_min", p.ReactionSuitabilityMin},
		{"reply_suitability_min", p.ReplySuitabilityMin},
		{"max_intrusion", p.MaxIntrusion},
	} {
		if math.IsNaN(check.value) || math.IsInf(check.value, 0) || check.value < 0 || check.value > 1 {
			return fmt.Errorf("%w: %s must be finite within [0,1], got %v", ErrInvalidProfile, check.name, check.value)
		}
	}

	const weightSumTolerance = 1e-9
	if sum := p.RelevanceWeight + p.ContributionWeight; math.Abs(sum-1) > weightSumTolerance {
		return fmt.Errorf("%w: relevance and contribution weights must sum to 1, got %v", ErrInvalidProfile, sum)
	}

	if p.AllowReact && p.ReactionThreshold > p.ReplyThreshold {
		return fmt.Errorf("%w: reaction threshold must not exceed the reply threshold", ErrInvalidProfile)
	}

	return nil
}

// sameDefinition reports whether two profiles have the same editable content
// (everything but the revision, the timestamps and the author).
func (p CustomProfile) sameDefinition(other CustomProfile) bool {
	p.Revision, p.CreatedAt, p.UpdatedAt, p.UpdatedBy = 0, time.Time{}, time.Time{}, 0
	other.Revision, other.CreatedAt, other.UpdatedAt, other.UpdatedBy = 0, time.Time{}, time.Time{}, 0

	return p == other
}

// AuditSummary is the compact value the audit log keeps for a profile:
// "name; react on, reply off; thresholds 0.35/0.45".
func (p CustomProfile) AuditSummary() string {
	state := func(on bool) string {
		if on {
			return "on"
		}

		return "off"
	}

	return fmt.Sprintf("%s; react %s, reply %s; thresholds %s/%s",
		p.Name, state(p.AllowReact), state(p.AllowReply),
		formatCoefficient(p.ReactionThreshold), formatCoefficient(p.ReplyThreshold))
}

// formatCoefficient is the compact form of the audit summary (four
// significant digits): it may print two close values alike.
func formatCoefficient(value float64) string {
	return fmt.Sprintf("%.4g", value)
}

// formatExactCoefficient prints the shortest text that reads back as the same
// number, so two different values never print alike.
func formatExactCoefficient(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}

// ProfileNamesEqual reports whether two profile names are the same name: equal
// under Unicode simple case folding, which is how the editor decides that a
// name is taken. The backup validator uses the same rule through
// profileNameKey, so a configuration the editor accepted always re-imports.
func ProfileNamesEqual(a, b string) bool {
	return strings.EqualFold(a, b)
}

// profileNameKey maps a name to a key that is equal for two names exactly when
// ProfileNamesEqual says they are the same: every rune is replaced by the
// smallest member of its simple-folding orbit (what strings.EqualFold
// compares). strings.ToLower is not the same relation ("İ" lowers to a
// different text than "I" does, "ſ" and "s" lower apart).
func profileNameKey(name string) string {
	var b strings.Builder
	for _, r := range name {
		smallest := r
		for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
			if folded < smallest {
				smallest = folded
			}
		}
		b.WriteRune(smallest)
	}

	return b.String()
}

// SortCustomProfiles orders profiles by name, case-insensitively.
func SortCustomProfiles(profiles []CustomProfile) {
	slices.SortStableFunc(profiles, func(a, b CustomProfile) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
}
