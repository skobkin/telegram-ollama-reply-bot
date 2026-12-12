package adminconfig

import (
	"slices"
	"testing"
)

// sharedFieldSections lists the fields that sit in more than one leaf
// section on purpose: the decision model matters to both the model picks and
// the interactivity setup.
var sharedFieldSections = map[string]bool{"systemone_model": true}

// sectionFieldCounts counts, per field name, the leaf sections of a scope that hold it.
func sectionFieldCounts(global bool) map[string]int {
	counts := map[string]int{}
	for _, section := range Sections() {
		if len(section.Children) > 0 {
			continue
		}
		names := section.Chat
		if global {
			names = section.Global
		}
		for _, name := range names {
			counts[name]++
		}
	}

	return counts
}

func TestSectionsCoverEveryField(t *testing.T) {
	t.Parallel()

	for _, scope := range []struct {
		name   string
		global bool
		specs  []FieldSpec
	}{
		{"global", true, GlobalFieldSpecs()},
		{"chat", false, ChatFieldSpecs()},
	} {
		counts := sectionFieldCounts(scope.global)
		known := map[string]bool{}
		for _, spec := range scope.specs {
			known[spec.Name] = true
			// Decision instructions are edited with the prompts.
			if spec.Name == "decision_instructions" {
				if counts[spec.Name] != 0 {
					t.Errorf("%s: %s belongs to the prompts, not a section", scope.name, spec.Name)
				}

				continue
			}
			want := 1
			if sharedFieldSections[spec.Name] {
				want = 2
			}
			if counts[spec.Name] != want {
				t.Errorf("%s: field %s is in %d leaf sections, want %d", scope.name, spec.Name, counts[spec.Name], want)
			}
		}
		for name := range counts {
			if !known[name] {
				t.Errorf("%s: section lists %s, which is not a field of the scope", scope.name, name)
			}
		}
	}
}

func TestSectionsTableShape(t *testing.T) {
	t.Parallel()

	var codes []string
	for _, section := range Sections() {
		codes = append(codes, section.Code)
	}
	want := []string{"pe", "md", "ia", "rs", "ls", "tl", "tg", "tw", "ti", "ts", "sy"}
	if !slices.Equal(codes, want) {
		t.Fatalf("section codes = %v, want %v", codes, want)
	}

	for _, section := range Sections() {
		for _, child := range section.Children {
			found, ok := SectionByCode(child)
			if !ok || found.Parent != section.Code {
				t.Errorf("child %q of %q must exist and name it as its parent", child, section.Code)
			}
		}
	}
}

func TestSectionsReturnsACopy(t *testing.T) {
	t.Parallel()

	sections := Sections()
	sections[0].Title = "changed"
	sections[0].Global[0] = "changed"
	if again, _ := SectionByCode("pe"); again.Title == "changed" || again.Global[0] == "changed" {
		t.Fatal("mutating the returned table must not change the catalogue")
	}
}

func TestSectionByCodeAndAvailability(t *testing.T) {
	t.Parallel()

	if _, ok := SectionByCode("zz"); ok {
		t.Fatal("unknown code must not resolve")
	}
	tests := []struct {
		code   string
		global bool
		want   bool
	}{
		{"pe", true, true},
		{"pe", false, true},
		{"sy", true, true},
		{"sy", false, false}, // global-only
		{"tl", false, true},  // a sub-hub has children
		{"rs", false, true},
	}
	for _, tc := range tests {
		section, ok := SectionByCode(tc.code)
		if !ok {
			t.Fatalf("section %q missing", tc.code)
		}
		if got := section.AvailableIn(tc.global); got != tc.want {
			t.Errorf("%s.AvailableIn(%v) = %v, want %v", tc.code, tc.global, got, tc.want)
		}
	}
}
