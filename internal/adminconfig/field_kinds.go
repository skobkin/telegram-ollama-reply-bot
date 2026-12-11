package adminconfig

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	kib = 1 << 10
	mib = 1 << 20
)

func (spec FieldSpec) parseInt(raw string) (string, error) {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return "", fmt.Errorf("field %s: %q is not a whole number", spec.Name, raw)
	}
	if err := spec.checkRange(value); err != nil {
		return "", err
	}

	return strconv.FormatInt(value, 10), nil
}

func (spec FieldSpec) parseDuration(raw string) (string, error) {
	value, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("field %s: %q is not a duration such as 45s, 1m30s or 12h", spec.Name, raw)
	}
	if value%time.Millisecond != 0 {
		return "", fmt.Errorf("field %s: %q is more precise than a millisecond", spec.Name, raw)
	}
	if err := spec.checkRange(value.Milliseconds()); err != nil {
		return "", err
	}

	return FormatDuration(value), nil
}

func (spec FieldSpec) parseByteSize(raw string) (string, error) {
	text := strings.ToLower(strings.TrimSpace(raw))
	multiplier := int64(1)
	for _, suffix := range []struct {
		text       string
		multiplier int64
	}{{"kib", kib}, {"mib", mib}, {"b", 1}} {
		if trimmed, found := strings.CutSuffix(text, suffix.text); found {
			text, multiplier = strings.TrimSpace(trimmed), suffix.multiplier

			break
		}
	}
	number, err := strconv.ParseInt(text, 10, 64)
	// A count that overflows once multiplied would wrap around to a small
	// number and could pass the range check as a value nobody typed.
	if err != nil || number < 0 || number > math.MaxInt64/multiplier {
		return "", fmt.Errorf("field %s: %q is not a size such as 65536, 96 KiB or 2 MiB", spec.Name, raw)
	}
	value := number * multiplier
	if err := spec.checkRange(value); err != nil {
		return "", err
	}

	return strconv.FormatInt(value, 10), nil
}

func (spec FieldSpec) parseList(raw string) (string, error) {
	entries := make([]string, 0, len(spec.Enum))
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		if !spec.hasOption(entry) {
			return "", fmt.Errorf("field %s: unsupported entry %q; supported entries: %s", spec.Name, entry, spec.supportedEnumValues())
		}
		if seen[entry] {
			return "", fmt.Errorf("field %s: %q is listed twice", spec.Name, entry)
		}
		seen[entry] = true
		entries = append(entries, entry)
	}
	if len(entries) < spec.MinItems {
		return "", fmt.Errorf("field %s: at least %d entries are required", spec.Name, spec.MinItems)
	}

	return strings.Join(entries, ","), nil
}

func (spec FieldSpec) hasOption(value string) bool {
	for _, option := range spec.Enum {
		if option.Value == value {
			return true
		}
	}

	return false
}

func (spec FieldSpec) checkRange(value int64) error {
	if value < spec.Min || value > spec.Max {
		return fmt.Errorf("field %s: %s is outside the range %s", spec.Name, spec.formatBound(value), spec.rangeText())
	}

	return nil
}

// rangeText is "min–max" in the field's own units, e.g. "10s–15m".
func (spec FieldSpec) rangeText() string {
	text := spec.formatBound(spec.Min) + "–" + spec.formatBound(spec.Max)
	if spec.Unit != "" {
		text += " " + spec.Unit
	}

	return text
}

func (spec FieldSpec) formatBound(value int64) string {
	switch spec.Kind {
	case KindDuration:
		return FormatDuration(time.Duration(value) * time.Millisecond)
	case KindByteSize:
		return FormatBytes(value)
	default:
		return strconv.FormatInt(value, 10)
	}
}

// FormatValue renders a canonical value for screens. Kinds without a special
// form are returned unchanged.
func (spec FieldSpec) FormatValue(raw string) string {
	switch spec.Kind {
	case KindInt:
		if spec.Unit != "" {
			return raw + " " + spec.Unit
		}

		return raw
	case KindDuration:
		value, err := time.ParseDuration(raw)
		if err != nil {
			return raw
		}
		if value == 0 && spec.ZeroLabel != "" {
			return spec.ZeroLabel
		}

		return FormatDuration(value)
	case KindByteSize:
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return raw
		}

		return FormatBytes(value)
	case KindList:
		labels := make([]string, 0, len(spec.Enum))
		for _, entry := range strings.Split(raw, ",") {
			if entry = strings.TrimSpace(entry); entry != "" {
				labels = append(labels, spec.EnumLabel(entry))
			}
		}
		if len(labels) == 0 {
			return "none"
		}

		return strings.Join(labels, ", ")
	case KindEnum:
		return spec.EnumLabel(raw)
	default:
		return raw
	}
}

// ConstraintsLine summarizes the accepted values and the default, e.g.
// "Range 10s–15m · default 30s". It is empty for kinds without constraints
// worth stating.
func (spec FieldSpec) ConstraintsLine() string {
	switch spec.Kind {
	case KindInt, KindDuration, KindByteSize:
		line := "Range " + spec.rangeText()
		if spec.Kind == KindDuration && spec.Min == 0 && spec.ZeroLabel != "" {
			line += " (0s = " + spec.ZeroLabel + ")"
		}
		if spec.Default != "" {
			line += " · default " + spec.FormatValue(spec.Default)
		}

		return line
	case KindEnum, KindList:
		if spec.Default == "" {
			return ""
		}

		return "Default " + spec.FormatValue(spec.Default)
	default:
		return ""
	}
}

// FormatDuration renders a duration without zero trailing units: "12h"
// rather than "12h0m0s", "1m30s", "0s".
func FormatDuration(value time.Duration) string {
	text := value.String()
	if trimmed, found := strings.CutSuffix(text, "m0s"); found {
		text = trimmed + "m"
	}
	if trimmed, found := strings.CutSuffix(text, "h0m"); found {
		text = trimmed + "h"
	}

	return text
}

// FormatBytes renders a byte count in the largest binary unit that keeps at
// most two decimals: "96 KiB", "2 MiB", "1.5 KiB", "1000 B".
func FormatBytes(value int64) string {
	for _, unit := range []struct {
		size int64
		name string
	}{{mib, "MiB"}, {kib, "KiB"}} {
		if value < unit.size {
			continue
		}
		scaled := float64(value) / float64(unit.size)
		text := strconv.FormatFloat(scaled, 'f', -1, 64)
		if dot := strings.IndexByte(text, '.'); dot < 0 || len(text)-dot-1 <= 2 {
			return text + " " + unit.name
		}
	}

	return strconv.FormatInt(value, 10) + " B"
}

func isPrintableASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] > 0x7e {
			return false
		}
	}

	return true
}
