package utils

import (
	"slices"
	"testing"
)

func TestParseNamespaces(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"policy-exceptions", []string{"policy-exceptions"}},
		{"policy-exceptions,policy-exceptions-migrated", []string{"policy-exceptions", "policy-exceptions-migrated"}},
		{" a , b ,, a ,", []string{"a", "b"}},
		{",", nil},
	}
	for _, tt := range tests {
		if got := ParseNamespaces(tt.in); !slices.Equal(got, tt.want) {
			t.Errorf("ParseNamespaces(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
