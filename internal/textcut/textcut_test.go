package textcut

import (
	"testing"
	"unicode/utf8"
)

func TestBytes(t *testing.T) {
	tests := []struct {
		name  string
		input string
		max   int
		want  string
	}{
		{name: "ascii", input: "abcdef", max: 3, want: "abc"},
		{name: "two byte before rune", input: "aéz", max: 2, want: "a"},
		{name: "two byte exact rune", input: "aéz", max: 3, want: "aé"},
		{name: "three byte before rune", input: "a€z", max: 3, want: "a"},
		{name: "three byte middle rune", input: "a€z", max: 2, want: "a"},
		{name: "three byte exact rune", input: "a€z", max: 4, want: "a€"},
		{name: "four byte before rune", input: "a😀z", max: 4, want: "a"},
		{name: "four byte middle rune 1", input: "a😀z", max: 2, want: "a"},
		{name: "four byte middle rune 2", input: "a😀z", max: 3, want: "a"},
		{name: "four byte exact rune", input: "a😀z", max: 5, want: "a😀"},
		{name: "exact length", input: "hello", max: 5, want: "hello"},
		{name: "invalid bytes in prefix", input: "a\xffbcd", max: 4, want: "abc"},
		{name: "zero", input: "hello", max: 0, want: ""},
		{name: "negative", input: "hello", max: -1, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Bytes(tt.input, tt.max); got != tt.want {
				t.Fatalf("Bytes(%q, %d) = %q, want %q", tt.input, tt.max, got, tt.want)
			}
		})
	}
}

func TestBytesAlwaysValidAndWithinLimit(t *testing.T) {
	inputs := []string{"ascii", "é€😀", "a\xffb😀", "\xf0\x9f\x98"}
	for _, input := range inputs {
		for max := -1; max <= len(input)+1; max++ {
			got := Bytes(input, max)
			if !utf8.ValidString(got) {
				t.Errorf("Bytes(%q, %d) = %q, not valid UTF-8", input, max, got)
			}
			if len(got) > max && max > 0 {
				t.Errorf("Bytes(%q, %d) = %q, length %d exceeds limit", input, max, got, len(got))
			}
		}
	}
}
