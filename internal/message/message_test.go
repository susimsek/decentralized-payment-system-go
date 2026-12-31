package message

import "testing"

func TestLocale(t *testing.T) {
	for _, tc := range []struct{ header, want string }{
		{"", "en"},
		{"   ", "en"},
		{"tr", "tr"},
		{"tr-TR,tr;q=0.9,en;q=0.8", "tr"},
		{"en-US,en;q=0.9,tr;q=0.8", "en"},
		{"de, tr;q=0.8", "tr"},
		{"not a language", "en"},
	} {
		t.Run(tc.header, func(t *testing.T) {
			if got := Locale(tc.header); got != tc.want {
				t.Fatalf("Locale(%q) = %q, want %q", tc.header, got, tc.want)
			}
		})
	}
}

func TestTextFallsBackToEnglishThenKey(t *testing.T) {
	if got := Text("tr", "validation.required"); got == "validation.required" || got == "" {
		t.Fatalf("translated text = %q", got)
	}
	if got := Text("unknown", "validation.required"); got == "validation.required" || got == "" {
		t.Fatalf("English fallback = %q", got)
	}
	if got := Text("tr", "missing.key"); got != "missing.key" {
		t.Fatalf("unknown key fallback = %q", got)
	}
}

func TestLoadPanicsWhenEmbeddedCatalogIsMissing(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("load() did not fail for a missing embedded catalog")
		}
	}()
	load("i18n/missing.json")
}
