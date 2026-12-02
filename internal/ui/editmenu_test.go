package ui

import (
	"slices"
	"testing"
)

func TestEditMenuModel(t *testing.T) {
	labels := func(m *linkPopupModel) []string {
		var out []string
		for _, it := range m.items {
			out = append(out, it.label)
		}
		return out
	}
	for _, tc := range []struct {
		name                       string
		selected, editable, hasTxt bool
		want                       []string
	}{
		{"empty box", false, true, false, []string{"Paste"}},
		{"text, no selection", false, true, true, []string{"Paste", "Select all"}},
		{"selection", true, true, true, []string{"Cut", "Copy", "Paste", "Select all"}},
		{"read-only selection", true, false, true, []string{"Copy", "Select all"}},
		{"read-only empty", false, false, false, nil},
	} {
		if got := labels(editMenuModel(tc.selected, tc.editable, tc.hasTxt)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
