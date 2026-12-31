// Package message resolves embedded English and Turkish API messages.
package message

import (
	"embed"
	"encoding/json"
	"strings"

	"golang.org/x/text/language"
)

//go:embed i18n/*.json
var catalogFiles embed.FS

var supportedLanguages = []language.Tag{language.English, language.Turkish}
var matcher = language.NewMatcher(supportedLanguages)
var catalogs = map[string]map[string]string{
	"en": load("i18n/en.json"),
	"tr": load("i18n/tr.json"),
}

func load(path string) map[string]string {
	data, err := catalogFiles.ReadFile(path)
	if err != nil {
		panic(err)
	}
	var entries map[string]string
	if err := json.Unmarshal(data, &entries); err != nil {
		panic(err)
	}
	return entries
}

// Locale selects English or Turkish from an Accept-Language value.
func Locale(header string) string {
	if strings.TrimSpace(header) == "" {
		return "en"
	}
	tags, _, err := language.ParseAcceptLanguage(header)
	if err != nil || len(tags) == 0 {
		return "en"
	}
	_, index, _ := matcher.Match(tags...)
	if index == 1 {
		return "tr"
	}
	return "en"
}

// Text returns a localized message and falls back to English, then the key.
func Text(locale, key string) string {
	if value, ok := catalogs[locale][key]; ok {
		return value
	}
	if value, ok := catalogs["en"][key]; ok {
		return value
	}
	return key
}
