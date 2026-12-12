package interactivity

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// ProfileFromCustom builds the engine profile of a stored custom profile. A
// custom profile with both actions off is disabled: non-interactive
// everywhere, exactly like the built-in one.
func ProfileFromCustom(custom adminconfig.CustomProfile) Profile {
	return Profile{
		ID:                     custom.ID,
		DisplayName:            custom.Name,
		Enabled:                custom.AllowReact || custom.AllowReply,
		AllowReact:             custom.AllowReact,
		AllowReply:             custom.AllowReply,
		ReactionThreshold:      custom.ReactionThreshold,
		ReplyThreshold:         custom.ReplyThreshold,
		RelevanceWeight:        custom.RelevanceWeight,
		ContributionWeight:     custom.ContributionWeight,
		IntrusionPenalty:       custom.IntrusionPenalty,
		ReactionSuitabilityMin: custom.ReactionSuitabilityMin,
		ReplySuitabilityMin:    custom.ReplySuitabilityMin,
		MaxIntrusion:           custom.MaxIntrusion,
	}
}

// BuiltinProfileDefinition returns the coefficients of a built-in profile in
// the shape adminconfig stores them, for copying into a new custom profile.
// It is the adminconfig.BuiltinProfileSource of the wiring layer. The name
// carries the display name; the other bookkeeping fields stay empty.
func BuiltinProfileDefinition(id adminconfig.InteractionProfile) (adminconfig.CustomProfile, bool) {
	builtin, ok := ProfileByID(id)
	if !ok {
		return adminconfig.CustomProfile{}, false
	}

	return adminconfig.CustomProfile{
		Name:                   builtin.DisplayName,
		AllowReact:             builtin.AllowReact,
		AllowReply:             builtin.AllowReply,
		ReactionThreshold:      builtin.ReactionThreshold,
		ReplyThreshold:         builtin.ReplyThreshold,
		RelevanceWeight:        builtin.RelevanceWeight,
		ContributionWeight:     builtin.ContributionWeight,
		IntrusionPenalty:       builtin.IntrusionPenalty,
		ReactionSuitabilityMin: builtin.ReactionSuitabilityMin,
		ReplySuitabilityMin:    builtin.ReplySuitabilityMin,
		MaxIntrusion:           builtin.MaxIntrusion,
	}, true
}

// ProfileSource reads the stored custom profiles; *sqlite.Store implements it.
type ProfileSource interface {
	ListCustomProfiles(ctx context.Context) ([]adminconfig.CustomProfile, error)
}

// Catalog is the read side of the profile catalog: the five built-ins plus the
// named custom profiles, cached in memory so a decision never reads the store.
// It is safe for concurrent use. The adminconfig service reloads it after each
// profile write; until the first successful Reload only the built-ins resolve,
// and an unknown ID resolves to nothing (the engine ignores such a scope).
// A nil *Catalog serves the built-ins only.
type Catalog struct {
	source ProfileSource
	logger *slog.Logger

	mu     sync.RWMutex
	custom map[adminconfig.InteractionProfile]Profile
	// ordered lists the custom profiles by name.
	ordered []Profile
}

// NewCatalog builds a catalog over source. A nil logger uses slog.Default().
func NewCatalog(source ProfileSource, logger *slog.Logger) *Catalog {
	if logger == nil {
		logger = slog.Default()
	}

	return &Catalog{source: source, logger: logger}
}

// Reload replaces the cached custom profiles with the stored ones. On a read
// failure the cache stays as it was. A stored profile that fails validation is
// left out (it then resolves as unknown, so the engine ignores it) and logged
// by ID only.
//
// Reload does not order concurrent calls: callers serialize them. The
// adminconfig service does by running its hook under the write lock, and any
// other caller (a backup import) must reload under that lock too, or a slower
// reader could publish an older snapshot over a newer one.
func (c *Catalog) Reload(ctx context.Context) error {
	stored, err := c.source.ListCustomProfiles(ctx)
	if err != nil {
		return fmt.Errorf("reload custom profiles: %w", err)
	}

	custom := make(map[adminconfig.InteractionProfile]Profile, len(stored))
	ordered := make([]Profile, 0, len(stored))
	for _, record := range stored {
		profile := ProfileFromCustom(record)
		if err := ValidateProfile(profile); err != nil {
			c.logger.Warn("stored custom profile is invalid and is ignored", "profile_id", record.ID)

			continue
		}
		custom[record.ID] = profile
		ordered = append(ordered, profile)
	}

	c.mu.Lock()
	c.custom, c.ordered = custom, ordered
	c.mu.Unlock()

	return nil
}

// Lookup resolves a built-in or custom profile by ID.
func (c *Catalog) Lookup(id adminconfig.InteractionProfile) (Profile, bool) {
	if profile, ok := ProfileByID(id); ok {
		return profile, true
	}
	if c == nil {
		return Profile{}, false
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	profile, ok := c.custom[id]

	return profile, ok
}

// List returns the built-in profiles in settings-enum order, then the custom
// profiles by name. The slice is a copy.
func (c *Catalog) List() []Profile {
	profiles := Profiles()
	if c == nil {
		return profiles
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	return append(profiles, c.ordered...)
}

// CustomProfileOptions lists the custom profiles (ID and name) by name, the
// label source of adminconfig.ProfileCatalog. A nil Catalog has none.
func (c *Catalog) CustomProfileOptions() []adminconfig.EnumOption {
	if c == nil {
		return nil
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	options := make([]adminconfig.EnumOption, 0, len(c.ordered))
	for _, profile := range c.ordered {
		options = append(options, adminconfig.EnumOption{Value: string(profile.ID), Label: profile.DisplayName})
	}

	return options
}
