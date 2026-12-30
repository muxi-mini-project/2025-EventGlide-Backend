package dao

import "testing"

func TestLikePatternEscapesWildcards(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "招新", want: "%招新%"},
		{in: "100%", want: "%100!%%"},
		{in: "a_b", want: "%a!_b%"},
		{in: `c:\path`, want: `%c:\path%`},
		{in: `!%_`, want: "%!!!%!_%"},
		{in: `%_\`, want: `%!%!_\%`},
	}

	for _, tt := range tests {
		if got := likePattern(tt.in); got != tt.want {
			t.Fatalf("likePattern(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
