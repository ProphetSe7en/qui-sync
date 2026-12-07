package api

import "testing"

func TestValidBackupName(t *testing.T) {
	for name, want := range map[string]bool{
		"2026-12-06_17-00-49":     true,
		"copied-in-by-hand":       true,
		"":                        false,
		".":                       false,
		"..":                      false,
		"../../config":            false,
		"a/b":                     false,
		`..\config`:               false,
		"2026-12-06_17-00-49.tmp": false,
		"nul\x00byte":             false,
	} {
		if got := validBackupName(name); got != want {
			t.Errorf("validBackupName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSameEndpoint(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"http://qui:7476", "http://qui:7476", true},
		{"http://qui:7476/", " http://QUI:7476 ", true},
		{"http://evil.example", "http://qui:7476", false},
		{"", "", false},
		{"https://github.com/me/rules", "https://github.com/me/rules/", true},
		{"https://github.com/other/rules", "https://github.com/me/rules", false},
	}
	for _, c := range cases {
		if got := sameEndpoint(c.a, c.b); got != c.want {
			t.Errorf("sameEndpoint(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
