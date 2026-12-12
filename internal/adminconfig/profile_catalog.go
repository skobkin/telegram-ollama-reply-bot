package adminconfig

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
)

// DeletedProfileLabel is what a reference to a custom profile that no longer
// exists reads as. A stored reference cannot normally dangle (a referenced
// profile cannot be deleted); the label covers a stale cache or a restore.
const DeletedProfileLabel = "Deleted profile"

// ProfileCatalog is the read side of the custom profile catalog the labels
// come from (#163): the cached names the decision engine's catalog holds, so a
// label never reads the store. Existence checks for writes do not use it: they
// ask the store under the write lock.
type ProfileCatalog interface {
	// CustomProfileOptions lists the custom profiles as selectable options
	// (the ID and the name), ordered by name.
	CustomProfileOptions() []EnumOption
}

// profileCatalog is the process-wide label source installed by
// RegisterProfileCatalog. Labels are read through package functions
// (DisplayValue, InteractionProfileLabel) that every admin UI shares without a
// service at hand, so the catalog is registered once at wiring time.
var profileCatalog atomic.Pointer[ProfileCatalog]

// RegisterProfileCatalog installs the catalog the custom profile labels and
// options come from. It is process-wide, not per Service: set it once at
// wiring time (tests that install one remove it again with nil, and do not
// run in parallel with others reading labels).
func RegisterProfileCatalog(catalog ProfileCatalog) {
	if catalog == nil {
		profileCatalog.Store(nil)

		return
	}

	profileCatalog.Store(&catalog)
}

// customProfileOptions returns the installed catalog's custom options.
func customProfileOptions() []EnumOption {
	catalog := profileCatalog.Load()
	if catalog == nil {
		return nil
	}

	return (*catalog).CustomProfileOptions()
}

// customProfileLabel returns the name of a custom profile, or
// DeletedProfileLabel when the catalog does not know it.
func customProfileLabel(id InteractionProfile) string {
	for _, option := range customProfileOptions() {
		if option.Value == string(id) {
			return option.Label
		}
	}

	return DeletedProfileLabel
}

// ProfileEnumOptions lists every selectable interaction profile: the built-in
// ones in their fixed order, then the custom ones by name. The settings
// fields' own Enum stays the built-in list (the Telegram menu offers the
// custom ones through its own picker); the web form offers this list.
func ProfileEnumOptions() []EnumOption {
	options := InteractionProfileEnumOptions()

	return append(options, customProfileOptions()...)
}

// checkProfileExists refuses a custom profile reference to a profile the store
// does not hold. It reads the store, not the label cache, and must run under
// writeMu: DeleteProfile holds the same lock while it checks references, so a
// reference written after this check cannot outlive a delete. Other values
// (built-ins, clears) pass; shape errors were rejected by the field spec.
func (s *Service) checkProfileExists(ctx context.Context, field, value string) error {
	if !IsProfileField(field) || !IsCustomProfileID(InteractionProfile(value)) {
		return nil
	}

	profiles, err := s.profileStore()
	if err != nil {
		return err
	}

	_, found, err := profiles.GetCustomProfile(ctx, InteractionProfile(value))
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("field %s: %w", field, ErrProfileNotFound)
	}

	return nil
}

// checkAppliedProfiles runs checkProfileExists over the changes of a batch.
// A reference to a missing profile is reported per field (FieldErrors); any
// other failure (a store error) is returned as itself, so it takes the normal
// failure path instead of reaching a form as a field message.
func (s *Service) checkAppliedProfiles(ctx context.Context, applied []StoredChange) error {
	var failures FieldErrors
	for _, change := range applied {
		if change.Clear {
			continue
		}
		err := s.checkProfileExists(ctx, change.Field, change.Value)
		switch {
		case err == nil:
		case errors.Is(err, ErrProfileNotFound):
			if failures == nil {
				failures = make(FieldErrors)
			}
			failures[change.Field] = err
		default:
			return err
		}
	}
	if failures == nil {
		return nil
	}

	return failures
}
