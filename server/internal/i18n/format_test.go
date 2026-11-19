package i18n

import "testing"

func TestFormat(t *testing.T) {
	cases := []struct {
		text   string
		params map[string]any
		want   string
	}{
		{"{count} left this month", map[string]any{"count": 4}, "4 left this month"},
		{"{a} and {b}", map[string]any{"a": "x", "b": int64(2)}, "x and 2"},
		// JSON numbers arrive as float64: whole values print without a fraction.
		{"{v}%", map[string]any{"v": float64(45)}, "45%"},
		{"{v}", map[string]any{"v": 45.25}, "45.2"},
		// A missing parameter stays visible instead of vanishing.
		{"Hello {name}", map[string]any{"other": 1}, "Hello {name}"},
		{"no placeholders", map[string]any{"a": 1}, "no placeholders"},
		{"unclosed {brace", map[string]any{"brace": 1}, "unclosed {brace"},
		{"{a}{a}", map[string]any{"a": "z"}, "zz"},
		{"", nil, ""},
	}
	for _, c := range cases {
		if got := Format(c.text, c.params); got != c.want {
			t.Errorf("Format(%q, %v) = %q, want %q", c.text, c.params, got, c.want)
		}
	}
}
