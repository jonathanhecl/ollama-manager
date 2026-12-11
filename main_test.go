package main

import "testing"

func TestTrimVersionTag(t *testing.T) {
	cases := map[string]string{
		"v1.0.12":  "1.0.12",
		"1.0.12":   "1.0.12",
		"dev":      "dev",
		"":         "",
		"v":        "",
		" v1.2.3 ": "1.2.3",
		"V1.2.3":   "V1.2.3",
	}
	for in, want := range cases {
		if got := trimVersionTag(in); got != want {
			t.Errorf("trimVersionTag(%q) = %q, want %q", in, got, want)
		}
	}
}
