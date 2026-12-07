package adminui

import (
	"regexp"
	"slices"
)

// The System One picker recommends D1 2B for proactive participation, based
// on deployment testing (docs/specs/interactive_participation.md). The
// recommendation is presentation only: it orders and marks buttons, never
// selects, persists, or rewrites a model ID, and applies to no other picker.

const (
	systemOneModelField = "systemone_model"

	recommendedMark = "⭐ "
	recommendedNote = "⭐ Recommended for proactive participation (D1 2B). Selecting it is still up to you.\n"
)

// recommendedSystemOnePattern matches a whole model ID naming D1 2B: the
// "d1-2b" alias, or LiquidAI's repository name, optionally with a GGUF and
// quantization suffix. It is anchored on purpose — a substring match would
// also take the Omni models and unrelated names.
var recommendedSystemOnePattern = regexp.MustCompile(
	`(?i)^(?:(?:hf\.co/)?LiquidAI/)?d1-2b(?:-GGUF)?(?:[-:](?:I?Q[0-9][A-Z0-9_]*|F16|F32|BF16))?(?:\.gguf)?$`,
)

func isRecommendedSystemOneModel(id string) bool {
	return recommendedSystemOnePattern.MatchString(id)
}

// orderSystemOneModels returns a copy of models with recommended IDs first,
// keeping the given order inside each group.
func orderSystemOneModels(models []string) []string {
	ordered := slices.Clone(models)
	slices.SortStableFunc(ordered, func(a, b string) int {
		switch aRecommended := isRecommendedSystemOneModel(a); {
		case aRecommended == isRecommendedSystemOneModel(b):
			return 0
		case aRecommended:
			return -1
		default:
			return 1
		}
	})

	return ordered
}

// modelButtonLabel is the display label of one picker entry. The mark is added
// on top of the ID's usual budget: taking it out of the budget would cut the
// quantization suffix that tells recommended entries apart.
func modelButtonLabel(code, id string) string {
	label := truncateRunes(id, 24)
	if systemOneCode, _ := FieldCode(systemOneModelField); code == systemOneCode && isRecommendedSystemOneModel(id) {
		return recommendedMark + label
	}

	return label
}
