package main

import "testing"

// A deb source naming several components used to sync only the first one
// (main), which is why `scrab search xfce4 --from ubuntu` answered "no packages
// matched xfce4": xfce4 lives in universe.
func TestSplitComponents(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", []string{"main"}},
		{"main", []string{"main"}},
		{"main,universe", []string{"main", "universe"}},
		{"main universe", []string{"main", "universe"}},
		{"universe, main ,multiverse", []string{"universe", "main", "multiverse"}},
	} {
		got := splitComponents(tc.in)
		if len(got) != len(tc.want) {
			t.Fatalf("%q -> %v, want %v", tc.in, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%q -> %v, want %v", tc.in, got, tc.want)
			}
		}
	}
}
