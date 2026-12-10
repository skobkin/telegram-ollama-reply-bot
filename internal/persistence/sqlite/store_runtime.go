package sqlite

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// runtimeColumn is the global_settings column of a runtime field: durations
// are stored in milliseconds, numbers as integers, the rest as text. Column
// names derive from the fixed spec table only, never from input.
func runtimeColumn(spec adminconfig.FieldSpec) string {
	if spec.Kind == adminconfig.KindDuration {
		return spec.Name + "_ms"
	}

	return spec.Name
}

// runtimeAssignment validates a runtime field value and converts it to its
// column value.
func runtimeAssignment(field, value string) (string, any, bool, error) {
	spec, ok := adminconfig.RuntimeFieldSpec(field)
	if !ok {
		return "", nil, false, nil
	}
	canonical, err := spec.ParseAndValidate(value)
	if err != nil {
		return "", nil, true, err
	}
	stored, err := runtimeColumnValue(spec, canonical)

	return runtimeColumn(spec), stored, true, err
}

func runtimeColumnValue(spec adminconfig.FieldSpec, canonical string) (any, error) {
	switch spec.Kind {
	case adminconfig.KindDuration:
		parsed, err := time.ParseDuration(canonical)

		return parsed.Milliseconds(), err
	case adminconfig.KindInt, adminconfig.KindByteSize:
		return strconv.ParseInt(canonical, 10, 64)
	default:
		return canonical, nil
	}
}

func isRuntimeColumn(column string) bool {
	for _, spec := range adminconfig.RuntimeFieldSpecs() {
		if runtimeColumn(spec) == column {
			return true
		}
	}

	return false
}

// getRuntimeSettings reads the runtime columns. A stored value that no longer
// passes validation (edited by hand) keeps its default rather than failing
// every request.
func (s *Store) getRuntimeSettings(ctx context.Context) (*adminconfig.RuntimeSettings, error) {
	specs := adminconfig.RuntimeFieldSpecs()
	columns := make([]string, 0, len(specs))
	values := make([]any, 0, len(specs))
	targets := make([]any, 0, len(specs))
	for _, spec := range specs {
		columns = append(columns, runtimeColumn(spec))
		values = append(values, nil)
	}
	for i := range values {
		targets = append(targets, &values[i])
	}

	query := `SELECT ` + strings.Join(columns, ", ") + ` FROM global_settings WHERE id = 1`
	if err := s.db.QueryRowContext(ctx, query).Scan(targets...); err != nil {
		return nil, fmt.Errorf("get runtime settings: %w", err)
	}

	settings := adminconfig.DefaultRuntimeSettings()
	for i, spec := range specs {
		canonical, ok := runtimeCanonical(spec, values[i])
		if !ok {
			continue
		}
		_ = settings.SetFieldValue(spec.Name, canonical)
	}

	return &settings, nil
}

func runtimeCanonical(spec adminconfig.FieldSpec, value any) (string, bool) {
	switch typed := value.(type) {
	case int64:
		if spec.Kind == adminconfig.KindDuration {
			return adminconfig.FormatDuration(time.Duration(typed) * time.Millisecond), true
		}

		return strconv.FormatInt(typed, 10), true
	case string:
		return typed, true
	case []byte:
		return string(typed), true
	default:
		return "", false
	}
}
