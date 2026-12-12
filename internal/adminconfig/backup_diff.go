package adminconfig

import (
	"fmt"
	"sort"
	"strings"
)

// SnapshotSection says which part of a snapshot a change belongs to.
type SnapshotSection string

const (
	SectionGlobal    SnapshotSection = "global"
	SectionChat      SnapshotSection = "chat"
	SectionPrompt    SnapshotSection = "prompt"
	SectionPolicy    SnapshotSection = "policy"
	SectionAllowlist SnapshotSection = "allowlist"
	SectionProfile   SnapshotSection = "profile"
)

// SnapshotChangeKind says what a replace does to one item.
type SnapshotChangeKind string

const (
	// ChangeSet gives a global field that sits at its default a value.
	ChangeSet SnapshotChangeKind = "set"
	// ChangeChanged replaces one value with another.
	ChangeChanged SnapshotChangeKind = "changed"
	// ChangeReset returns a global field to its default because the snapshot
	// does not mention it.
	ChangeReset SnapshotChangeKind = "reset"
	// ChangeAdded adds a chat override, prompt, allowlist chat or custom
	// profile.
	ChangeAdded SnapshotChangeKind = "added"
	// ChangeRemoved removes a chat override, prompt, allowlist chat or custom
	// profile.
	ChangeRemoved SnapshotChangeKind = "removed"
)

// SnapshotChange is one item a replace would change. Settings and the access
// policy carry their values in Before and After; prompts carry line counts
// instead of text, and allowlist chats carry neither. A custom profile carries
// its name in Name (the new name for a change) and its ID in ProfileID, and a
// one-line summary of its settings in Before and After (see
// SnapshotProfile.Summary).
type SnapshotChange struct {
	Section SnapshotSection
	// ChatID is the chat of a chat setting, chat prompt or allowlist change;
	// 0 for the global scope.
	ChatID int64
	// Name is the settings field or prompt feature; "access_policy" for the
	// policy and "" for an allowlist chat.
	Name   string
	Kind   SnapshotChangeKind
	Before string
	After  string
	// BeforeLines and AfterLines count a prompt's lines; 0 means no prompt.
	BeforeLines int
	AfterLines  int
	// ProfileID is the custom profile of a SectionProfile change.
	ProfileID InteractionProfile
}

// DiffSnapshot lists what replacing the configuration described by current
// with incoming would change, in a stable order: global fields in spec
// order, then chat overrides, prompts, the policy, the allowlist and the
// custom profiles. A global
// field absent from incoming counts as its default. Both snapshots are
// compared in canonical form.
func DiffSnapshot(current, incoming Snapshot) []SnapshotChange {
	current, incoming = normalizeSnapshot(current), normalizeSnapshot(incoming)

	changes := diffGlobal(current, incoming)
	changes = append(changes, diffChats(current, incoming)...)
	changes = append(changes, diffPrompts(current, incoming)...)
	changes = append(changes, diffAccess(current, incoming)...)
	changes = append(changes, diffProfiles(current, incoming)...)

	return changes
}

// resolvedGlobal returns every global field of the snapshot, with the default
// (or "" for a clearable field) where the snapshot does not mention one.
func resolvedGlobal(snap Snapshot) map[string]string {
	specs := GlobalFieldSpecs()
	resolved := make(map[string]string, len(specs))
	for _, spec := range specs {
		if value, ok := snap.Global[spec.Name]; ok {
			resolved[spec.Name] = value
		} else {
			resolved[spec.Name] = GlobalFieldDefault(spec)
		}
	}

	return resolved
}

func diffGlobal(current, incoming Snapshot) []SnapshotChange {
	before, after := resolvedGlobal(current), resolvedGlobal(incoming)

	var changes []SnapshotChange
	for _, spec := range GlobalFieldSpecs() {
		if before[spec.Name] == after[spec.Name] {
			continue
		}

		kind := ChangeChanged
		switch _, mentioned := incoming.Global[spec.Name]; {
		case !mentioned:
			kind = ChangeReset
		case before[spec.Name] == GlobalFieldDefault(spec):
			kind = ChangeSet
		}
		changes = append(changes, SnapshotChange{
			Section: SectionGlobal, Name: spec.Name, Kind: kind,
			Before: before[spec.Name], After: after[spec.Name],
		})
	}

	return changes
}

func diffChats(current, incoming Snapshot) []SnapshotChange {
	before, after := chatOverrideMap(current), chatOverrideMap(incoming)

	ids := make([]int64, 0, len(before)+len(after))
	for id := range before {
		ids = append(ids, id)
	}
	for id := range after {
		if _, ok := before[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	var changes []SnapshotChange
	for _, id := range ids {
		for _, spec := range ChatFieldSpecs() {
			old, had := before[id][spec.Name]
			updated, has := after[id][spec.Name]

			switch {
			case had && has && old != updated:
				changes = append(changes, SnapshotChange{Section: SectionChat, ChatID: id, Name: spec.Name, Kind: ChangeChanged, Before: old, After: updated})
			case has && !had:
				changes = append(changes, SnapshotChange{Section: SectionChat, ChatID: id, Name: spec.Name, Kind: ChangeAdded, After: updated})
			case had && !has:
				changes = append(changes, SnapshotChange{Section: SectionChat, ChatID: id, Name: spec.Name, Kind: ChangeRemoved, Before: old})
			}
		}
	}

	return changes
}

// chatOverrideMap indexes the overrides by chat. A chat with no override is
// the same as one that is not listed.
func chatOverrideMap(snap Snapshot) map[int64]map[string]string {
	overrides := make(map[int64]map[string]string, len(snap.Chats))
	for _, chat := range snap.Chats {
		if len(chat.Settings) > 0 {
			overrides[chat.ChatID] = chat.Settings
		}
	}

	return overrides
}

func diffPrompts(current, incoming Snapshot) []SnapshotChange {
	before, after := promptMap(current), promptMap(incoming)

	keys := make([]promptKey, 0, len(before)+len(after))
	for key := range before {
		keys = append(keys, key)
	}
	for key := range after {
		if _, ok := before[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if (keys[i].chatID == 0) != (keys[j].chatID == 0) {
			return keys[i].chatID == 0
		}
		if keys[i].chatID != keys[j].chatID {
			return keys[i].chatID < keys[j].chatID
		}

		return keys[i].feature < keys[j].feature
	})

	var changes []SnapshotChange
	for _, key := range keys {
		old, had := before[key]
		updated, has := after[key]
		change := SnapshotChange{Section: SectionPrompt, ChatID: key.chatID, Name: string(key.feature)}

		switch {
		case had && has && old != updated:
			change.Kind, change.BeforeLines, change.AfterLines = ChangeChanged, countLines(old), countLines(updated)
		case has && !had:
			change.Kind, change.AfterLines = ChangeAdded, countLines(updated)
		case had && !has:
			change.Kind, change.BeforeLines = ChangeRemoved, countLines(old)
		default:
			continue
		}
		changes = append(changes, change)
	}

	return changes
}

func promptMap(snap Snapshot) map[promptKey]string {
	prompts := make(map[promptKey]string, len(snap.Prompts))
	for _, prompt := range snap.Prompts {
		prompts[promptKey{chatID: prompt.ChatID, feature: prompt.Feature}] = prompt.Body
	}

	return prompts
}

// countLines counts the lines of a prompt body; an empty body has none.
func countLines(body string) int {
	if body == "" {
		return 0
	}

	return strings.Count(strings.TrimSuffix(body, "\n"), "\n") + 1
}

func diffAccess(current, incoming Snapshot) []SnapshotChange {
	var changes []SnapshotChange
	if current.Access.Policy != incoming.Access.Policy {
		changes = append(changes, SnapshotChange{
			Section: SectionPolicy, Name: "access_policy", Kind: ChangeChanged,
			Before: string(current.Access.Policy), After: string(incoming.Access.Policy),
		})
	}

	before := make(map[int64]bool, len(current.Access.Allowlist))
	for _, id := range current.Access.Allowlist {
		before[id] = true
	}
	after := make(map[int64]bool, len(incoming.Access.Allowlist))
	for _, id := range incoming.Access.Allowlist {
		after[id] = true
	}

	for _, id := range incoming.Access.Allowlist {
		if !before[id] {
			changes = append(changes, SnapshotChange{Section: SectionAllowlist, ChatID: id, Kind: ChangeAdded})
		}
	}
	for _, id := range current.Access.Allowlist {
		if !after[id] {
			changes = append(changes, SnapshotChange{Section: SectionAllowlist, ChatID: id, Kind: ChangeRemoved})
		}
	}

	return changes
}

// Summary renders the whole content of a profile on one line, for the import
// review: every coefficient, so two profiles that differ in any of them read
// differently.
func (p SnapshotProfile) Summary() string {
	state := func(on bool) string {
		if on {
			return "on"
		}

		return "off"
	}

	return fmt.Sprintf("react %s, reply %s; thresholds %s/%s; weights relevance %s, contribution %s; intrusion penalty %s, max %s; suitability minimums %s/%s",
		state(p.AllowReact), state(p.AllowReply),
		formatExactCoefficient(p.ReactionThreshold), formatExactCoefficient(p.ReplyThreshold),
		formatExactCoefficient(p.RelevanceWeight), formatExactCoefficient(p.ContributionWeight),
		formatExactCoefficient(p.IntrusionPenalty), formatExactCoefficient(p.MaxIntrusion),
		formatExactCoefficient(p.ReactionSuitabilityMin), formatExactCoefficient(p.ReplySuitabilityMin))
}

// diffProfiles lists the custom profiles a replace adds, changes (any field,
// the name included) and removes, by ID, in ID order.
func diffProfiles(current, incoming Snapshot) []SnapshotChange {
	before := make(map[InteractionProfile]SnapshotProfile, len(current.CustomProfiles))
	for _, profile := range current.CustomProfiles {
		before[profile.ID] = profile
	}
	after := make(map[InteractionProfile]SnapshotProfile, len(incoming.CustomProfiles))
	for _, profile := range incoming.CustomProfiles {
		after[profile.ID] = profile
	}

	ids := make([]InteractionProfile, 0, len(before)+len(after))
	for id := range before {
		ids = append(ids, id)
	}
	for id := range after {
		if _, ok := before[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	var changes []SnapshotChange
	for _, id := range ids {
		old, had := before[id]
		updated, has := after[id]
		change := SnapshotChange{Section: SectionProfile, ProfileID: id}

		switch {
		case had && has && old != updated:
			change.Kind, change.Name, change.Before, change.After = ChangeChanged, updated.Name, old.Name+"; "+old.Summary(), updated.Name+"; "+updated.Summary()
		case has && !had:
			change.Kind, change.Name, change.After = ChangeAdded, updated.Name, updated.Name+"; "+updated.Summary()
		case had && !has:
			change.Kind, change.Name, change.Before = ChangeRemoved, old.Name, old.Name+"; "+old.Summary()
		default:
			continue
		}
		changes = append(changes, change)
	}

	return changes
}
