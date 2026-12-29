package main

import "testing"

func TestParseAndCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v3.7.7", "3.7.7", 0},
		{"3.7.7", "3.7.6", 1},
		{"3.7.7", "3.8.0", -1},
		{"3.8.0", "3.8.0-beta.1", 1},
		{"3.8.0-beta.2", "3.8.0-beta.10", -1},
		{"3.8.0-beta.1", "3.8.0-beta.2", -1},
		{"3.8.0-beta.1", "3.8.0-alpha.9", 1},
		{"3.8.0-rc.1", "3.8.0-beta.9", 1},
		{"3.7.7+build.1", "3.7.7+build.2", 0},
	}
	for _, tc := range cases {
		a, err := ParseVersion(tc.a)
		if err != nil {
			t.Fatalf("ParseVersion(%q): %v", tc.a, err)
		}
		b, err := ParseVersion(tc.b)
		if err != nil {
			t.Fatalf("ParseVersion(%q): %v", tc.b, err)
		}
		if got := CompareVersions(a, b); got != tc.want {
			t.Errorf("Compare(%s, %s) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestParseVersionInvalid(t *testing.T) {
	for _, raw := range []string{"", "v", "3.7", "3.7.x", "3.7.7-", "3.7.7-beta..1", "3.7.7-beta_1"} {
		if _, err := ParseVersion(raw); err == nil {
			t.Errorf("ParseVersion(%q) should fail", raw)
		}
	}
}
