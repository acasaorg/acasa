// Package texts renders shared interface and server messages generated from
// acasa-translations (docs/architecture/i18n.md). Never edit files under data/
// by hand; update acasa-translations and run "make texts".
package texts

import (
	"embed"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
)

//go:embed data/en.json data/ro.json
var catalogFS embed.FS

// DefaultLanguage is used when no language is configured or a language is unknown.
const DefaultLanguage = "en"

type node struct {
	Type    string            `json:"t"`
	Value   string            `json:"v,omitempty"`
	Name    string            `json:"n,omitempty"`
	Offset  float64           `json:"offset,omitempty"`
	Ordinal bool              `json:"ordinal,omitempty"`
	Options map[string][]node `json:"opts,omitempty"`
}

var (
	loadOnce sync.Once
	catalogs map[string]map[string][]node
	loadErr  error
)

func load() map[string]map[string][]node {
	loadOnce.Do(func() {
		catalogs = make(map[string]map[string][]node, 2)
		for _, lang := range []string{"en", "ro"} {
			raw, err := catalogFS.ReadFile("data/" + lang + ".json")
			if err != nil {
				loadErr = err
				return
			}
			var msgs map[string][]node
			if err := json.Unmarshal(raw, &msgs); err != nil {
				loadErr = err
				return
			}
			catalogs[lang] = msgs
		}
	})
	if loadErr != nil {
		panic(fmt.Sprintf("internal/texts: broken embedded catalog: %v", loadErr))
	}
	return catalogs
}

// Supported reports whether lang (e.g. "en", "ro") is a supported language code.
func Supported(lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "en", "ro":
		return true
	default:
		return false
	}
}

// Normalize validates and normalizes a configured language code. Empty returns
// DefaultLanguage; an unsupported code returns ("", false).
func Normalize(lang string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(lang))
	if s == "" {
		return DefaultLanguage, true
	}
	if base, _, ok := strings.Cut(s, "-"); ok {
		s = base
	}
	if !Supported(s) {
		return "", false
	}
	return s, true
}

// Format renders key in lang with vars. Unknown languages fall back to English.
// Unknown keys return ("", false). Missing variables render safely without panicking.
func Format(lang, key string, vars map[string]string) (string, bool) {
	all := load()
	norm, ok := Normalize(lang)
	if !ok {
		norm = DefaultLanguage
	}
	nodes, found := all[norm][key]
	if !found {
		norm = DefaultLanguage
		nodes, found = all[DefaultLanguage][key]
		if !found {
			return "", false
		}
	}
	var b strings.Builder
	renderNodes(&b, norm, nodes, vars, "")
	return b.String(), true
}

func renderNodes(b *strings.Builder, lang string, nodes []node, vars map[string]string, pound string) {
	for _, n := range nodes {
		switch n.Type {
		case "text":
			b.WriteString(n.Value)
		case "arg":
			if v, ok := vars[n.Name]; ok && v != "" {
				b.WriteString(v)
			} else {
				b.WriteString("?")
			}
		case "pound":
			if pound != "" {
				b.WriteString(pound)
			} else {
				b.WriteByte('#')
			}
		case "plural":
			renderPlural(b, lang, n, vars)
		case "select":
			branch := n.Options[vars[n.Name]]
			if branch == nil {
				branch = n.Options["other"]
			}
			renderNodes(b, lang, branch, vars, pound)
		}
	}
}

func renderPlural(b *strings.Builder, lang string, n node, vars map[string]string) {
	raw := strings.TrimSpace(vars[n.Name])
	val, fracDigits, valid := parseNumber(raw)
	if !valid {
		// Missing or non-numeric count: fall back safely to "other" without crashing.
		fallbackPound := raw
		if fallbackPound == "" {
			fallbackPound = "?"
		}
		branch := n.Options["other"]
		renderNodes(b, lang, branch, vars, fallbackPound)
		return
	}

	// Exact match (=0, =1, ...) is checked before offset subtraction, per ICU spec.
	if fracDigits == 0 {
		exactKey := "=" + strconv.FormatInt(int64(val), 10)
		if branch, ok := n.Options[exactKey]; ok {
			renderNodes(b, lang, branch, vars, formatNumber(val-n.Offset, fracDigits))
			return
		}
	}

	adj := val - n.Offset
	cat := pluralCategory(lang, adj, fracDigits, n.Ordinal)
	branch, ok := n.Options[cat]
	if !ok {
		branch = n.Options["other"]
	}
	renderNodes(b, lang, branch, vars, formatNumber(adj, fracDigits))
}

func parseNumber(raw string) (val float64, fracDigits int, ok bool) {
	if raw == "" {
		return 0, 0, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, 0, false
	}
	if _, frac, hasDot := strings.Cut(raw, "."); hasDot {
		fracDigits = len(frac)
	}
	return v, fracDigits, true
}

func formatNumber(v float64, fracDigits int) string {
	if fracDigits == 0 && math.Trunc(v) == v {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', fracDigits, 64)
}

// pluralCategory implements CLDR cardinal/ordinal plural categories for supported languages.
func pluralCategory(lang string, n float64, fracDigits int, ordinal bool) string {
	absN := math.Abs(n)
	intPart := int64(math.Trunc(absN))
	if ordinal {
		switch lang {
		case "ro":
			if intPart == 1 && fracDigits == 0 {
				return "one"
			}
			return "other"
		default:
			mod10, mod100 := intPart%10, intPart%100
			switch {
			case fracDigits == 0 && mod10 == 1 && mod100 != 11:
				return "one"
			case fracDigits == 0 && mod10 == 2 && mod100 != 12:
				return "two"
			case fracDigits == 0 && mod10 == 3 && mod100 != 13:
				return "few"
			default:
				return "other"
			}
		}
	}

	switch lang {
	case "ro":
		// CLDR Romanian cardinal:
		// one:   i = 1 and v = 0
		// few:   v != 0 or n = 0 or (n != 1 and n % 100 in 1..19)
		// other: everything else (20..99, 100, 120..199, ...)
		if intPart == 1 && fracDigits == 0 {
			return "one"
		}
		if fracDigits != 0 || absN == 0 {
			return "few"
		}
		mod100 := intPart % 100
		if mod100 >= 1 && mod100 <= 19 {
			return "few"
		}
		return "other"
	default:
		// CLDR English cardinal: one when i = 1 and v = 0, else other.
		if intPart == 1 && fracDigits == 0 {
			return "one"
		}
		return "other"
	}
}
