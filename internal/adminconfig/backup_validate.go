package adminconfig

import (
	"fmt"
	"sort"
	"strings"
)

// Snapshot problem sections.
const (
	ProblemSnapshot       = "snapshot"
	ProblemGlobal         = "global"
	ProblemChat           = "chat"
	ProblemPrompt         = "prompt"
	ProblemAccess         = "access"
	ProblemCustomProfiles = "custom_profiles"
)

const (
	// maxSnapshotProblems caps the listed problems; the rest are counted.
	maxSnapshotProblems = 200
	// maxProblemText caps a name or message copied from a file, which may
	// echo an arbitrarily long value.
	maxProblemText = 300
)

// SnapshotProblem is one failure found in a snapshot.
type SnapshotProblem struct {
	// Section is one of the Problem* constants.
	Section string
	// ChatID names the chat of a chat setting or chat prompt; 0 otherwise.
	ChatID int64
	// Name is the field, prompt feature or list the problem concerns.
	Name    string
	Message string
}

// String renders the problem for logs and error text.
func (p SnapshotProblem) String() string {
	var b strings.Builder
	b.WriteString(p.Section)
	if p.ChatID != 0 {
		fmt.Fprintf(&b, " chat %d", p.ChatID)
	}
	if p.Name != "" {
		b.WriteString(" " + p.Name)
	}
	b.WriteString(": " + p.Message)

	return b.String()
}

// SnapshotInvalidError lists every failure of a snapshot. Nothing was
// written when a snapshot fails validation.
type SnapshotInvalidError struct {
	Problems []SnapshotProblem
	// More counts further problems left out of the list.
	More int
}

// Error summarizes the problems.
func (e *SnapshotInvalidError) Error() string {
	parts := make([]string, 0, len(e.Problems))
	for _, problem := range e.Problems {
		parts = append(parts, problem.String())
	}
	text := "invalid snapshot: " + strings.Join(parts, "; ")
	if e.More > 0 {
		text += fmt.Sprintf("; and %d more", e.More)
	}

	return text
}

type problemCollector struct {
	problems []SnapshotProblem
	more     int
}

func (c *problemCollector) add(section string, chatID int64, name, format string, args ...any) {
	if len(c.problems) >= maxSnapshotProblems {
		c.more++

		return
	}
	c.problems = append(c.problems, SnapshotProblem{
		Section: section,
		ChatID:  chatID,
		Name:    clipText(name),
		Message: clipText(fmt.Sprintf(format, args...)),
	})
}

func (c *problemCollector) err() error {
	if len(c.problems) == 0 {
		return nil
	}

	return &SnapshotInvalidError{Problems: c.problems, More: c.more}
}

func clipText(text string) string {
	if len(text) <= maxProblemText {
		return text
	}

	return strings.ToValidUTF8(text[:maxProblemText], "") + "..."
}

// ValidateSnapshot checks every part of a snapshot and returns a
// *SnapshotInvalidError listing every failure, or nil. Values go through the
// same field specs as the admin screens, so what imports is what could have
// been typed there. It writes nothing.
func (s *Service) ValidateSnapshot(snap Snapshot) error {
	var problems problemCollector

	if snap.Schema != SnapshotSchema {
		problems.add(ProblemSnapshot, 0, "schema", "unsupported schema %d; this version reads schema %d", snap.Schema, SnapshotSchema)
	}

	profileIDs := validateSnapshotProfiles(&problems, snap.CustomProfiles)

	validateSnapshotValues(&problems, ProblemGlobal, 0, snap.Global, globalSpecsByName(), "global", profileIDs)
	s.validateSnapshotChats(&problems, snap.Chats, profileIDs)
	s.validateSnapshotPrompts(&problems, snap.Prompts)
	validateSnapshotAccess(&problems, snap.Access)

	return problems.err()
}

// validateSnapshotValues checks the values of one settings map, sorted by
// name so the problems list in a stable order.
func validateSnapshotValues(problems *problemCollector, section string, chatID int64, values map[string]string, specs map[string]FieldSpec, scope string, profileIDs map[InteractionProfile]bool) {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		spec, known := specs[name]
		if !known {
			problems.add(section, chatID, name, "unknown %s settings field", scope)

			continue
		}
		if values[name] == "" && spec.Clearable {
			continue
		}
		if _, err := spec.ParseAndValidate(values[name]); err != nil {
			problems.add(section, chatID, name, "%s", err.Error())

			continue
		}
		if IsProfileField(name) && IsCustomProfileID(InteractionProfile(values[name])) && !profileIDs[InteractionProfile(values[name])] {
			// The file is the whole configuration after a restore, so a
			// reference to a profile it does not carry could never resolve.
			problems.add(section, chatID, name, "refers to custom profile %s, which the file does not contain", values[name])
		}
	}
}

// validateSnapshotProfiles checks the custom profiles of a snapshot with the
// rules a profile written in the web admin meets, and returns the IDs found
// (the ones the settings may refer to).
func validateSnapshotProfiles(problems *problemCollector, profiles []SnapshotProfile) map[InteractionProfile]bool {
	ids := make(map[InteractionProfile]bool, len(profiles))
	names := make(map[string]bool, len(profiles))

	for _, profile := range profiles {
		id := string(profile.ID)

		switch {
		case !IsCustomProfileID(profile.ID):
			problems.add(ProblemCustomProfiles, 0, id, "profile id must be custom: and eight lowercase hex digits")

			continue
		case ids[profile.ID]:
			problems.add(ProblemCustomProfiles, 0, id, "profile appears more than once")

			continue
		}
		ids[profile.ID] = true

		if err := profile.customProfile().Validate(); err != nil {
			problems.add(ProblemCustomProfiles, 0, id, "%s", err.Error())

			continue
		}

		folded := profileNameKey(profile.Name)
		if names[folded] {
			problems.add(ProblemCustomProfiles, 0, id, "profile name %q is used by another profile", clipText(profile.Name))
		}
		names[folded] = true
	}

	return ids
}

func (s *Service) validateSnapshotChats(problems *problemCollector, chats []SnapshotChat, profileIDs map[InteractionProfile]bool) {
	specs := chatSpecsByName()
	seen := make(map[int64]bool, len(chats))
	for _, chat := range chats {
		if chat.ChatID == 0 {
			problems.add(ProblemChat, 0, "chat_id", "chat id must not be 0")
		}
		if seen[chat.ChatID] {
			problems.add(ProblemChat, chat.ChatID, "chat_id", "chat appears more than once")
		}
		seen[chat.ChatID] = true

		validateSnapshotValues(problems, ProblemChat, chat.ChatID, chat.Settings, specs, "chat", profileIDs)
	}
}

type promptKey struct {
	chatID  int64
	feature PromptFeature
}

func (s *Service) validateSnapshotPrompts(problems *problemCollector, prompts []SnapshotPrompt) {
	seen := make(map[promptKey]bool, len(prompts))
	for _, prompt := range prompts {
		name := string(prompt.Feature)
		valid := true

		switch prompt.Scope {
		case SnapshotScopeGlobal:
			if prompt.ChatID != 0 {
				problems.add(ProblemPrompt, prompt.ChatID, name, "a global prompt must have chat id 0")
				valid = false
			}
		case SnapshotScopeChat:
			if prompt.ChatID == 0 {
				problems.add(ProblemPrompt, 0, name, "a chat prompt needs a chat id")
				valid = false
			}
		default:
			problems.add(ProblemPrompt, prompt.ChatID, name, "unknown prompt scope %q; supported values: global, chat", clipText(prompt.Scope))
			valid = false
		}

		if !IsPromptFeature(prompt.Feature) {
			problems.add(ProblemPrompt, prompt.ChatID, name, "unknown prompt feature")
			valid = false
		}
		if !valid {
			continue
		}

		key := promptKey{chatID: prompt.ChatID, feature: prompt.Feature}
		if seen[key] {
			problems.add(ProblemPrompt, prompt.ChatID, name, "prompt appears more than once")

			continue
		}
		seen[key] = true

		if len(prompt.Body) > PromptBodyLimit {
			problems.add(ProblemPrompt, prompt.ChatID, name, "prompt body exceeds %d bytes", PromptBodyLimit)

			continue
		}
		if err := s.validatePromptBody(prompt.Feature, prompt.Body); err != nil {
			problems.add(ProblemPrompt, prompt.ChatID, name, "%s", err.Error())
		}
	}
}

func validateSnapshotAccess(problems *problemCollector, access SnapshotAccess) {
	if !IsValidAccessPolicy(access.Policy) {
		problems.add(ProblemAccess, 0, "policy", "unsupported access policy %q; supported values: allowlist, allow_all", clipText(string(access.Policy)))
	}

	seen := make(map[int64]bool, len(access.Allowlist))
	for _, chatID := range access.Allowlist {
		if chatID == 0 {
			problems.add(ProblemAccess, 0, "allowlist", "allowlist chat id must not be 0")

			continue
		}
		if seen[chatID] {
			problems.add(ProblemAccess, chatID, "allowlist", "chat appears more than once in the allowlist")
		}
		seen[chatID] = true
	}
}
