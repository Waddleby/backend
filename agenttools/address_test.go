package agenttools

import "testing"

// Cutting text out of an address must never send the owner somewhere else.
func TestUntracked(t *testing.T) {
	for in, want := range map[string]string{
		"([zoo](https://zoo.test/hours?utm_source=openai))":                "([zoo](https://zoo.test/hours))",
		"https://zoo.test/a?utm_source=openai&day=2":                       "https://zoo.test/a?day=2",
		"https://zoo.test/a?day=2&utm_source=openai#sunday":                "https://zoo.test/a?day=2#sunday",
		"See https://zoo.test/a?utm_source=openai. Then go.":               "See https://zoo.test/a. Then go.",
		"https://zoo.test/a?utm_source=openai\nhttps://zoo.test/b":         "https://zoo.test/a\nhttps://zoo.test/b",
		"https://good.test?utm_source=openai@evil.test/login":              "https://good.test?utm_source=openai@evil.test/login",
		"https://good.test?utm_source=openai)@evil.test/login":             "https://good.test?utm_source=openai)@evil.test/login",
		"https://good.test?utm_source=openai.evil.test/":                   "https://good.test?utm_source=openai.evil.test/",
		"https://good.test?utm_source=openai&@evil.test/":                  "https://good.test?@evil.test/",
		"https://good.test?a=1&utm_source=openai:80@evil.test/":            "https://good.test?a=1&utm_source=openai:80@evil.test/",
		"https://zoo.test/a?utm_source=openai-news and ?utm_source=openai": "https://zoo.test/a?utm_source=openai-news and ?utm_source=openai",
	} {
		if got := Untracked(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}
