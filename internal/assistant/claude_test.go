package assistant

import "testing"

func TestNewModelPicksTheService(t *testing.T) {
	cases := []struct {
		name string
		conn Connection
		want string
	}{
		{"no key, no assistant", Connection{}, ""},
		{"anthropic key", Connection{AnthropicKey: "a"}, DefaultModel},
		{"anthropic wins over openrouter", Connection{AnthropicKey: "a", OpenRouterKey: "o"}, DefaultModel},
		{"openrouter key", Connection{OpenRouterKey: "o"}, DefaultOpenRouterModel},
		{"override", Connection{OpenRouterKey: "o", Model: "anthropic/claude-opus-5.5"}, "anthropic/claude-opus-5.5"},
	}
	for _, c := range cases {
		model, id := NewModel(c.conn)
		if id != c.want || (model == nil) != (c.want == "") {
			t.Errorf("%s: got model=%v id=%q, want id %q", c.name, model != nil, id, c.want)
		}
	}
}
