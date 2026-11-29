package main

import "testing"

func TestScratchURL(t *testing.T) {
	for _, c := range []struct{ server, kind, prompt, want string }{
		{"https://ai.example.dev/", "", "", "https://ai.example.dev/d/dev1/scratch/new"},
		{"https://ai.example.dev", "terminal", "", "https://ai.example.dev/d/dev1/scratch/new?kind=terminal"},
		{"https://ai.example.dev", "", "  fix the wifi & dns ", "https://ai.example.dev/d/dev1/scratch/new?prompt=fix+the+wifi+%26+dns"},
	} {
		if got := scratchURL(c.server, "dev1", c.kind, c.prompt); got != c.want {
			t.Errorf("scratchURL(%q, %q, %q) = %q, want %q", c.server, c.kind, c.prompt, got, c.want)
		}
	}
}
