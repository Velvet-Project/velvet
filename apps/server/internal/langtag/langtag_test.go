package langtag

import "testing"

func TestNormalize(t *testing.T) {
	for input, want := range map[string]string{
		"": "", " ": "", "und": "", "UND": "", "en": "en", "EN": "en", "en-gb": "en-GB", "pt-BR": "pt-BR",
		"zh-hant": "zh-Hant", "zh-hant-tw": "zh-Hant-TW", "es-419": "es-419", "tlh": "tlh",
	} {
		if got, ok := Normalize(input); !ok || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
	for _, input := range []string{"e", "english", "en_US", "en-", "en-USA", "en-US-x", "und-US", "x-klingon",
		"en-Latn-US-1", "e1", "en-12", "zh-Hant-Hant"} {
		if got, ok := Normalize(input); ok {
			t.Errorf("Normalize(%q) = %q, accepted", input, got)
		}
	}
}
