package sqlite

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// The settings backup exports and restores the global and chat settings by
// their FieldSpecs. These guards fail when a migration adds a settings column
// or a spec without the backup learning about it.

// A freshly migrated database holds, for every global field, exactly the value
// a backup import resets an absent field to. A migration that seeds another
// starting value would make "restore a file that omits the field" differ from
// "a fresh installation".
func TestFreshStoreHoldsTheBackupDefaultOfEveryGlobalField(t *testing.T) {
	store := openTestStore(t)

	global, err := store.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatalf("read global settings: %v", err)
	}

	for _, spec := range adminconfig.GlobalFieldSpecs() {
		if got, want := adminconfig.GlobalFieldValue(global, spec.Name), adminconfig.GlobalFieldDefault(spec); got != want {
			t.Errorf("global field %s on a fresh store = %q, backup default = %q", spec.Name, got, want)
		}
	}
}

// tableColumns lists the columns of a table, in table order.
func tableColumns(t *testing.T, store *Store, table string) []string {
	t.Helper()

	rows, err := store.db.QueryContext(context.Background(), `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatalf("table_info %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()

	var columns []string

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan column: %v", err)
		}

		columns = append(columns, name)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}

	return columns
}

// storageColumns lists the columns a field may be stored in: durations are stored in
// milliseconds, in a column with an _ms suffix.
func storageColumns(spec adminconfig.FieldSpec) []string {
	if spec.Kind == adminconfig.KindDuration {
		return []string{spec.Name + "_ms", spec.Name}
	}

	return []string{spec.Name}
}

// Every column of the settings tables is a FieldSpec the backup carries, or is
// listed here with the reason the backup does not export it as a field.
func TestSettingsColumnsAreCoveredByFieldSpecsOrIgnored(t *testing.T) {
	store := openTestStore(t)

	for _, tc := range []struct {
		table  string
		specs  []adminconfig.FieldSpec
		ignore map[string]string
	}{
		{
			table: "global_settings",
			specs: adminconfig.GlobalFieldSpecs(),
			ignore: map[string]string{
				"id":            "single-row key",
				"updated_by":    "admin ID, never exported",
				"updated_at":    "never exported",
				"access_policy": "exported as access.policy",
			},
		},
		{
			table: "chat_settings",
			specs: adminconfig.ChatFieldSpecs(),
			ignore: map[string]string{
				"chat_id":    "exported as chat_id",
				"updated_by": "admin ID, never exported",
				"updated_at": "never exported",
			},
		},
	} {
		columns := tableColumns(t, store, tc.table)
		covered := map[string]bool{}

		for _, spec := range tc.specs {
			var found bool

			for _, column := range storageColumns(spec) {
				if slices.Contains(columns, column) {
					covered[column], found = true, true

					break
				}
			}

			if !found {
				t.Errorf("%s has no column for field %s", tc.table, spec.Name)
			}
		}

		for _, column := range columns {
			if covered[column] {
				continue
			}

			if _, ignored := tc.ignore[column]; !ignored {
				t.Errorf("column %s.%s has no FieldSpec and is not on the backup ignore list: "+
					"add a spec so the backup carries it, or list it here with the reason", tc.table, column)
			}
		}

		for column := range tc.ignore {
			if !slices.Contains(columns, column) {
				t.Errorf("ignore list names %s.%s, which does not exist", tc.table, column)
			}
		}
	}
}

// Every column of the custom profile table is a field of the backup's profile
// record, or is bookkeeping the backup leaves out (an import stamps it).
func TestProfileColumnsAreCarriedByTheBackupOrIgnored(t *testing.T) {
	store := openTestStore(t)

	carried := map[string]bool{}
	recordType := reflect.TypeFor[adminconfig.SnapshotProfile]()
	for i := range recordType.NumField() {
		carried[strings.Split(recordType.Field(i).Tag.Get("json"), ",")[0]] = true
	}

	ignored := map[string]string{
		"revision":   "stamped by the import",
		"created_at": "stamped by the import",
		"updated_at": "stamped by the import",
		"updated_by": "admin ID, never exported",
	}

	columns := tableColumns(t, store, "interaction_profiles")
	for _, column := range columns {
		if _, skip := ignored[column]; !carried[column] && !skip {
			t.Errorf("column interaction_profiles.%s is not in the backup's profile record and not on the ignore list: "+
				"add it to adminconfig.SnapshotProfile, or list it here with the reason", column)
		}
	}

	for field := range carried {
		if !slices.Contains(columns, field) {
			t.Errorf("the backup's profile record carries %q, which is no column of interaction_profiles", field)
		}
	}
}
