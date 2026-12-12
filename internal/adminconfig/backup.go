package adminconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"
)

// SnapshotSchema is the payload schema version this build reads and writes.
const SnapshotSchema = 1

// Prompt scopes of a snapshot.
const (
	SnapshotScopeGlobal = "global"
	SnapshotScopeChat   = "chat"
)

// ErrSnapshotSchema reports a payload of a schema this build does not read.
var ErrSnapshotSchema = errors.New("unsupported snapshot schema")

// Snapshot is the settings backup payload: everything a full configuration
// replace restores, as the JSON the backup file carries. It holds no
// updated_by or updated_at (they name admins), and never chat history,
// statistics, stickers, reminders, the audit log, sessions, secrets or the
// chat catalog.
type Snapshot struct {
	Schema     int       `json:"schema"`
	AppVersion string    `json:"app_version"`
	ExportedAt time.Time `json:"exported_at"`
	// Global holds the canonical value of every global field. A field absent
	// from a file takes its default on import.
	Global  map[string]string `json:"global"`
	Chats   []SnapshotChat    `json:"chats"`
	Prompts []SnapshotPrompt  `json:"prompts"`
	Access  SnapshotAccess    `json:"access"`
	// CustomProfiles holds every named custom interaction profile (#163). A
	// file made before they existed carries an empty list, which imports as
	// "no custom profiles".
	CustomProfiles []SnapshotProfile `json:"custom_profiles"`
}

// SnapshotProfile is one custom interaction profile of a backup: its ID, name
// and coefficients. The revision and the author are bookkeeping of one
// database and stay out of the file (updated_by names an admin); an import
// stamps them.
type SnapshotProfile struct {
	ID                     InteractionProfile `json:"id"`
	Name                   string             `json:"name"`
	AllowReact             bool               `json:"allow_react"`
	AllowReply             bool               `json:"allow_reply"`
	ReactionThreshold      float64            `json:"reaction_threshold"`
	ReplyThreshold         float64            `json:"reply_threshold"`
	RelevanceWeight        float64            `json:"relevance_weight"`
	ContributionWeight     float64            `json:"contribution_weight"`
	IntrusionPenalty       float64            `json:"intrusion_penalty"`
	ReactionSuitabilityMin float64            `json:"reaction_suitability_min"`
	ReplySuitabilityMin    float64            `json:"reply_suitability_min"`
	MaxIntrusion           float64            `json:"max_intrusion"`
}

// snapshotProfileOf drops the bookkeeping fields of a stored profile.
func snapshotProfileOf(p CustomProfile) SnapshotProfile {
	return SnapshotProfile{
		ID: p.ID, Name: p.Name, AllowReact: p.AllowReact, AllowReply: p.AllowReply,
		ReactionThreshold: p.ReactionThreshold, ReplyThreshold: p.ReplyThreshold,
		RelevanceWeight: p.RelevanceWeight, ContributionWeight: p.ContributionWeight,
		IntrusionPenalty: p.IntrusionPenalty, ReactionSuitabilityMin: p.ReactionSuitabilityMin,
		ReplySuitabilityMin: p.ReplySuitabilityMin, MaxIntrusion: p.MaxIntrusion,
	}
}

// customProfile is the stored form; the revision and timestamps are the
// store's to set.
func (p SnapshotProfile) customProfile() CustomProfile {
	return CustomProfile{
		ID: p.ID, Name: p.Name, AllowReact: p.AllowReact, AllowReply: p.AllowReply,
		ReactionThreshold: p.ReactionThreshold, ReplyThreshold: p.ReplyThreshold,
		RelevanceWeight: p.RelevanceWeight, ContributionWeight: p.ContributionWeight,
		IntrusionPenalty: p.IntrusionPenalty, ReactionSuitabilityMin: p.ReactionSuitabilityMin,
		ReplySuitabilityMin: p.ReplySuitabilityMin, MaxIntrusion: p.MaxIntrusion,
	}
}

// SnapshotChat holds the overrides of one chat: only the fields the chat
// sets; every other field inherits.
type SnapshotChat struct {
	ChatID   int64             `json:"chat_id"`
	Settings map[string]string `json:"settings"`
}

// SnapshotPrompt is one stored prompt row. ChatID is 0 for the global scope.
type SnapshotPrompt struct {
	Scope   string        `json:"scope"`
	ChatID  int64         `json:"chat_id"`
	Feature PromptFeature `json:"feature"`
	Body    string        `json:"body"`
}

// SnapshotAccess is the access policy and the allowlist.
type SnapshotAccess struct {
	Policy    AccessPolicy `json:"policy"`
	Allowlist []int64      `json:"allowlist"`
}

// freshGlobalDefaults holds the starting value of the global fields that have
// no FieldSpec.Default. A spec default would make the admin screens offer
// "reset to default" for them, which they do not today; a backup import still
// needs one, to reset a field its file does not mention. The values are what
// a fresh installation starts with (the column defaults of the migrations),
// not what a given database was seeded with. The three text defaults equal
// llm.DefaultCharacterName, DefaultLanguage and DefaultGender; adminconfig
// cannot import llm, and a test in internal/llm keeps them equal.
var freshGlobalDefaults = map[string]string{
	"character_name":                  "bot",
	"language":                        "Russian",
	"gender":                          "neutral",
	"default_interactivity_mode":      string(InteractivityDisabled),
	"default_auto_summary_enabled":    "false",
	"show_reply_previews":             "false",
	"default_preview_mode":            string(PreviewModeTools),
	"stale_message_age":               string(DefaultStaleMessageAge),
	"keep_tool_history":               "true",
	"web_search_enabled":              "true",
	"url_fetch_policy":                string(DefaultURLFetchPolicy),
	"image_generation_enabled":        "true",
	"image_recognition_enabled":       "true",
	"describe_images_before_deciding": "false",
	"scheduled_tasks_enabled":         "false",
	"default_interaction_profile":     string(ProfileNonInteractive),
}

// GlobalFieldDefault returns the value a global field has on a fresh
// installation: "" for the clearable fields, whose unset state it is.
func GlobalFieldDefault(spec FieldSpec) string {
	if value, ok := freshGlobalDefaults[spec.Name]; ok {
		return value
	}

	return spec.Default
}

// ChatOverrides is one chat's overrides in a ConfigurationReplacement.
type ChatOverrides struct {
	ChatID   int64
	Settings map[string]string
}

// ConfigurationReplacement is the complete configuration a store writes on a
// full replace. Global holds every global field with its canonical value,
// absent fields already resolved to their defaults; chats not listed lose
// every override.
type ConfigurationReplacement struct {
	Global       map[string]string
	Chats        []ChatOverrides
	Prompts      []PromptTemplate
	AccessPolicy AccessPolicy
	Allowlist    []int64
	// Profiles is every custom interaction profile after the replace: the
	// store writes it before anything that refers to a profile, and a profile
	// not listed is removed. The revision, timestamps and author of each row
	// are the store's to set.
	Profiles []CustomProfile
}

// EncodeSnapshot encodes a snapshot as the payload JSON, for the backup file.
// The encoding is deterministic: maps are written in key order, and the
// lists exactly as given (normalized by ExportSnapshot).
func EncodeSnapshot(snap Snapshot) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(withEmptyLists(snap)); err != nil {
		return nil, fmt.Errorf("encode snapshot: %w", err)
	}

	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// DecodeSnapshot parses a payload strictly: unknown fields, trailing data and
// any schema other than SnapshotSchema are refused. It checks the shape only;
// ValidateSnapshot checks the values.
func DecodeSnapshot(data []byte) (Snapshot, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	var snap Snapshot
	if err := decoder.Decode(&snap); err != nil {
		return Snapshot{}, fmt.Errorf("decode snapshot: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Snapshot{}, errors.New("decode snapshot: unexpected data after the payload")
	}

	if snap.Schema != SnapshotSchema {
		return Snapshot{}, fmt.Errorf("%w %d: this version reads schema %d", ErrSnapshotSchema, snap.Schema, SnapshotSchema)
	}

	return withEmptyLists(snap), nil
}

// withEmptyLists returns the snapshot with nil lists and maps replaced by
// empty ones, so they encode as [] and {} rather than null.
func withEmptyLists(snap Snapshot) Snapshot {
	if snap.Global == nil {
		snap.Global = map[string]string{}
	}
	if snap.Chats == nil {
		snap.Chats = []SnapshotChat{}
	}
	for i, chat := range snap.Chats {
		if chat.Settings == nil {
			snap.Chats[i].Settings = map[string]string{}
		}
	}
	if snap.Prompts == nil {
		snap.Prompts = []SnapshotPrompt{}
	}
	if snap.Access.Allowlist == nil {
		snap.Access.Allowlist = []int64{}
	}
	if snap.CustomProfiles == nil {
		snap.CustomProfiles = []SnapshotProfile{}
	}

	return snap
}

// normalizeSnapshot returns a copy in canonical form: values canonicalized
// where they parse, lists sorted, nothing nil. Values that do not parse stay
// as they are; ValidateSnapshot reports them. Duplicates are kept, for the
// same reason.
func normalizeSnapshot(snap Snapshot) Snapshot {
	out := Snapshot{
		Schema:         snap.Schema,
		AppVersion:     snap.AppVersion,
		ExportedAt:     snap.ExportedAt,
		Global:         canonicalValues(snap.Global, globalSpecsByName()),
		Chats:          make([]SnapshotChat, 0, len(snap.Chats)),
		Prompts:        append([]SnapshotPrompt{}, snap.Prompts...),
		Access:         SnapshotAccess{Policy: snap.Access.Policy, Allowlist: append([]int64{}, snap.Access.Allowlist...)},
		CustomProfiles: append([]SnapshotProfile{}, snap.CustomProfiles...),
	}

	chatSpecs := chatSpecsByName()
	for _, chat := range snap.Chats {
		out.Chats = append(out.Chats, SnapshotChat{ChatID: chat.ChatID, Settings: canonicalValues(chat.Settings, chatSpecs)})
	}
	sort.SliceStable(out.Chats, func(i, j int) bool { return out.Chats[i].ChatID < out.Chats[j].ChatID })

	sort.SliceStable(out.Prompts, func(i, j int) bool {
		a, b := out.Prompts[i], out.Prompts[j]
		if (a.ChatID == 0) != (b.ChatID == 0) {
			return a.ChatID == 0
		}
		if a.ChatID != b.ChatID {
			return a.ChatID < b.ChatID
		}

		return a.Feature < b.Feature
	})
	sort.Slice(out.Access.Allowlist, func(i, j int) bool { return out.Access.Allowlist[i] < out.Access.Allowlist[j] })
	sort.SliceStable(out.CustomProfiles, func(i, j int) bool { return out.CustomProfiles[i].ID < out.CustomProfiles[j].ID })

	return out
}

// canonicalValues returns a copy of the values with each one that its spec
// accepts replaced by its canonical form. Clearable global fields keep an
// explicit empty value, which is how they hold their unset state.
func canonicalValues(values map[string]string, specs map[string]FieldSpec) map[string]string {
	out := make(map[string]string, len(values))
	for name, value := range values {
		spec, known := specs[name]
		switch {
		case !known:
			out[name] = value
		case value == "" && spec.Clearable:
			out[name] = ""
		default:
			if canonical, err := spec.ParseAndValidate(value); err == nil {
				out[name] = canonical
			} else {
				out[name] = value
			}
		}
	}

	return out
}

func globalSpecsByName() map[string]FieldSpec {
	specs := GlobalFieldSpecs()
	byName := make(map[string]FieldSpec, len(specs))
	for _, spec := range specs {
		byName[spec.Name] = spec
	}

	return byName
}

func chatSpecsByName() map[string]FieldSpec {
	specs := ChatFieldSpecs()
	byName := make(map[string]FieldSpec, len(specs))
	for _, spec := range specs {
		byName[spec.Name] = spec
	}

	return byName
}
