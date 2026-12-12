package adminconfig

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

// ErrProfileBuiltin reports an attempt to change or delete a built-in
// profile: only custom profiles are written.
var ErrProfileBuiltin = errors.New("built-in profiles cannot be changed")

// ErrProfileSourceMissing reports that no built-in profile source was
// installed, so a built-in profile cannot be copied.
var ErrProfileSourceMissing = errors.New("built-in profile source is not configured")

// ErrProfilesUnsupported reports a store without the custom profile catalog.
var ErrProfilesUnsupported = errors.New("store does not keep custom profiles")

// maxProfileIDAttempts bounds the retries when a random ID is already taken.
const maxProfileIDAttempts = 8

// BuiltinProfileSource returns the coefficients of a built-in profile as a
// CustomProfile (name, ID and bookkeeping fields are ignored). The policy of
// the built-ins lives in internal/interactivity, which imports this package,
// so the wiring layer supplies it.
type BuiltinProfileSource func(id InteractionProfile) (CustomProfile, bool)

// SetBuiltinProfileSource installs the source CreateProfile copies built-in
// profiles from. It is set once at wiring time.
func (s *Service) SetBuiltinProfileSource(source BuiltinProfileSource) {
	s.builtinProfiles = source
}

// OnProfilesChanged installs the hook run after every stored change of the
// custom profile catalog (create, update, delete), still under the write lock
// and after the audit record. The catalog the decision engine reads reloads
// there, so the hook runs under the lock on purpose: calls are serialized and
// a reload always sees the change that triggered it. It must not call back
// into the service's write methods. A hook failure is retried once, then
// logged (no values), reported to the OnProfilesReloadFailed reporter and never
// undoes the change.
func (s *Service) OnProfilesChanged(hook func(ctx context.Context) error) {
	s.profilesChanged = hook
}

// OnProfilesReloadFailed installs the reporter called with the error of a
// catalog reload that failed twice (a stored change the engine cannot see
// yet). The wiring layer points it at its error reporting; the error carries
// no profile content. Set once at wiring time.
func (s *Service) OnProfilesReloadFailed(report func(err error)) {
	s.profilesReloadFailed = report
}

// postCommitTimeout bounds the steps that follow a committed profile write.
const postCommitTimeout = 5 * time.Second

// postCommitContext returns the context of the steps after a committed write
// (re-read, audit record, catalog reload). They must finish even when the
// request that caused the write was canceled meanwhile: the change is stored,
// so the log and the catalog have to follow it. The context keeps the
// request's values (the audit source) and has its own deadline.
func postCommitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), postCommitTimeout)
}

// notifyProfilesChanged runs the hook, when one is installed, and retries it
// once. It must run under writeMu.
func (s *Service) notifyProfilesChanged(ctx context.Context) {
	if s.profilesChanged == nil {
		return
	}

	err := s.profilesChanged(ctx)
	if err != nil {
		err = s.profilesChanged(ctx)
	}
	if err == nil {
		return
	}

	s.logProfileFailure("custom profile catalog reload failed after a stored change", err)
	if s.profilesReloadFailed != nil {
		s.profilesReloadFailed(err)
	}
}

// ListProfiles returns the custom profiles ordered by name.
func (s *Service) ListProfiles(ctx context.Context) ([]CustomProfile, error) {
	profiles, err := s.profileStore()
	if err != nil {
		return nil, err
	}

	return profiles.ListCustomProfiles(ctx)
}

// GetProfile returns one custom profile.
func (s *Service) GetProfile(ctx context.Context, id InteractionProfile) (CustomProfile, bool, error) {
	profiles, err := s.profileStore()
	if err != nil {
		return CustomProfile{}, false, err
	}

	return profiles.GetCustomProfile(ctx, id)
}

// ProfileUsage is where the settings use a profile: the global default and/or
// the chats overriding it.
type ProfileUsage struct {
	// Global is true when the global default profile is the profile.
	Global bool
	// ChatIDs are the chats whose override is the profile, in ascending order.
	ChatIDs []int64
}

// ProfileUsage reports where the settings use the profile (built-in or
// custom). It is a read for display: DeleteProfile re-checks under the write
// lock.
func (s *Service) ProfileUsage(ctx context.Context, id InteractionProfile) (ProfileUsage, error) {
	profiles, err := s.profileStore()
	if err != nil {
		return ProfileUsage{}, err
	}

	global, chatIDs, err := profiles.ProfileReferences(ctx, id)
	if err != nil {
		return ProfileUsage{}, err
	}
	slices.Sort(chatIDs)

	return ProfileUsage{Global: global, ChatIDs: chatIDs}, nil
}

// CreateProfile stores a new custom profile named name whose coefficients are
// copied from the built-in or custom profile copyFrom, and returns it.
// Validation failures wrap ErrInvalidProfile; a taken name is
// ErrProfileNameTaken. It records profile.create.
func (s *Service) CreateProfile(ctx context.Context, copyFrom InteractionProfile, name string, actorID int64) (CustomProfile, error) {
	name = strings.TrimSpace(name)
	if err := ValidateProfileName(name); err != nil {
		return CustomProfile{}, err
	}
	profiles, err := s.profileStore()
	if err != nil {
		return CustomProfile{}, err
	}

	var created CustomProfile

	err = s.locked(func() error {
		profile, err := s.profileToCopy(ctx, profiles, copyFrom)
		if err != nil {
			return err
		}

		profile.Name = name
		if err := profile.Validate(); err != nil {
			return err
		}
		if err := s.ensureProfileNameFree(ctx, profiles, "", name); err != nil {
			return err
		}

		profile.ID, err = s.freshProfileID(ctx, profiles)
		if err != nil {
			return err
		}
		now := s.now()
		profile.Revision, profile.CreatedAt, profile.UpdatedAt, profile.UpdatedBy = 1, now, now, actorID

		if err := profiles.InsertCustomProfile(ctx, profile); err != nil {
			return err
		}

		// Committed: the rest runs even when the request was canceled.
		postCtx, cancel := postCommitContext(ctx)
		defer cancel()

		created = s.storedProfileOr(postCtx, profiles, profile)
		s.recordAudit(postCtx, actorID, audit.Event{
			Action: audit.ActionProfileCreate, Scope: audit.ScopeGlobal,
			Target: string(profile.ID), NewValue: profile.AuditSummary(),
		})
		s.notifyProfilesChanged(postCtx)

		return nil
	})
	if err != nil {
		return CustomProfile{}, err
	}

	return created, nil
}

// UpdateProfile saves the editable content of the custom profile profile.ID
// (name, actions and coefficients) when its stored revision is still
// expectedRevision, and returns the stored profile: ErrProfileStale otherwise.
// A save that changes nothing writes nothing, keeps the revision and records
// nothing. It records profile.update.
func (s *Service) UpdateProfile(ctx context.Context, profile CustomProfile, expectedRevision int64, actorID int64) (CustomProfile, error) {
	if err := writableProfileID(profile.ID); err != nil {
		return CustomProfile{}, err
	}
	profile.Name = strings.TrimSpace(profile.Name)
	if err := profile.Validate(); err != nil {
		return CustomProfile{}, err
	}
	profiles, err := s.profileStore()
	if err != nil {
		return CustomProfile{}, err
	}

	var stored CustomProfile

	err = s.locked(func() error {
		current, found, err := profiles.GetCustomProfile(ctx, profile.ID)
		if err != nil {
			return err
		}
		if !found {
			return ErrProfileNotFound
		}
		if current.Revision != expectedRevision {
			return ErrProfileStale
		}
		stored = current

		if profile.sameDefinition(current) {
			return nil
		}
		if err := s.ensureProfileNameFree(ctx, profiles, profile.ID, profile.Name); err != nil {
			return err
		}

		profile.UpdatedAt, profile.UpdatedBy = s.now(), actorID
		if err := profiles.UpdateCustomProfile(ctx, profile, expectedRevision); err != nil {
			return err
		}

		// Committed: the rest runs even when the request was canceled.
		postCtx, cancel := postCommitContext(ctx)
		defer cancel()

		profile.CreatedAt, profile.Revision = current.CreatedAt, expectedRevision+1
		stored = s.storedProfileOr(postCtx, profiles, profile)
		s.recordAudit(postCtx, actorID, audit.Event{
			Action: audit.ActionProfileUpdate, Scope: audit.ScopeGlobal, Target: string(profile.ID),
			OldValue: current.AuditSummary(), NewValue: stored.AuditSummary(),
		})
		s.notifyProfilesChanged(postCtx)

		return nil
	})
	if err != nil {
		return CustomProfile{}, err
	}

	return stored, nil
}

// DeleteProfile removes a custom profile. A profile the global default or a
// chat override still uses is refused with ErrProfileReferenced, listing them:
// the settings writes run under the same lock, so a reference cannot appear
// between the check and the delete. It records profile.delete.
func (s *Service) DeleteProfile(ctx context.Context, id InteractionProfile, actorID int64) error {
	if err := writableProfileID(id); err != nil {
		return err
	}
	profiles, err := s.profileStore()
	if err != nil {
		return err
	}

	return s.locked(func() error {
		current, found, err := profiles.GetCustomProfile(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return ErrProfileNotFound
		}

		global, chatIDs, err := profiles.ProfileReferences(ctx, id)
		if err != nil {
			return err
		}
		if global || len(chatIDs) > 0 {
			slices.Sort(chatIDs)

			return ErrProfileReferenced{Global: global, ChatIDs: chatIDs}
		}

		if err := profiles.DeleteCustomProfile(ctx, id); err != nil {
			return err
		}

		// Committed: the rest runs even when the request was canceled.
		postCtx, cancel := postCommitContext(ctx)
		defer cancel()

		s.recordAudit(postCtx, actorID, audit.Event{
			Action: audit.ActionProfileDelete, Scope: audit.ScopeGlobal,
			Target: string(id), OldValue: current.AuditSummary(),
		})
		s.notifyProfilesChanged(postCtx)

		return nil
	})
}

// storedProfileOr re-reads a profile just written, so the caller gets the
// stored form (timestamps at the store's precision). A failed re-read is not a
// failed write: the locally built value stands in.
func (s *Service) storedProfileOr(ctx context.Context, profiles ProfileStore, written CustomProfile) CustomProfile {
	stored, found, err := profiles.GetCustomProfile(ctx, written.ID)
	if err != nil || !found {
		return written
	}

	return stored
}

// writableProfileID rejects an ID that cannot name a custom profile: the
// built-ins are named out, any other shape is simply unknown.
func writableProfileID(id InteractionProfile) error {
	switch {
	case IsValidInteractionProfile(id):
		return ErrProfileBuiltin
	case !IsCustomProfileID(id):
		return ErrProfileNotFound
	default:
		return nil
	}
}

// profileToCopy resolves the profile whose coefficients a new profile starts
// from.
func (s *Service) profileToCopy(ctx context.Context, profiles ProfileStore, id InteractionProfile) (CustomProfile, error) {
	if IsCustomProfileID(id) {
		profile, found, err := profiles.GetCustomProfile(ctx, id)
		if err != nil {
			return CustomProfile{}, err
		}
		if !found {
			return CustomProfile{}, ErrProfileNotFound
		}

		return profile, nil
	}
	if !IsValidInteractionProfile(id) {
		return CustomProfile{}, ErrProfileNotFound
	}
	if s.builtinProfiles == nil {
		return CustomProfile{}, ErrProfileSourceMissing
	}
	profile, ok := s.builtinProfiles(id)
	if !ok {
		return CustomProfile{}, fmt.Errorf("built-in profile %q: %w", id, ErrProfileNotFound)
	}

	return profile, nil
}

// ensureProfileNameFree fails with ErrProfileNameTaken when a custom profile
// other than exceptID has the name, ignoring case. The store's unique index is
// the backstop.
func (s *Service) ensureProfileNameFree(ctx context.Context, profiles ProfileStore, exceptID InteractionProfile, name string) error {
	existing, err := profiles.ListCustomProfiles(ctx)
	if err != nil {
		return err
	}
	for _, other := range existing {
		if other.ID != exceptID && ProfileNamesEqual(other.Name, name) {
			return ErrProfileNameTaken
		}
	}

	return nil
}

// freshProfileID draws random IDs until one is unused.
func (s *Service) freshProfileID(ctx context.Context, profiles ProfileStore) (InteractionProfile, error) {
	for range maxProfileIDAttempts {
		id, err := NewCustomProfileID()
		if err != nil {
			return "", err
		}
		_, found, err := profiles.GetCustomProfile(ctx, id)
		if err != nil {
			return "", err
		}
		if !found {
			return id, nil
		}
	}

	return "", errors.New("no free profile id")
}

// logProfileFailure logs a profile failure with a fixed message and the error
// class only: errors can carry store details, never profile content.
func (s *Service) logProfileFailure(message string, err error) {
	logger := s.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Error(message, "error", err)
}

// profileStore returns the custom profile persistence of the service's store.
func (s *Service) profileStore() (ProfileStore, error) {
	profiles, ok := s.store.(ProfileStore)
	if !ok {
		return nil, ErrProfilesUnsupported
	}

	return profiles, nil
}
