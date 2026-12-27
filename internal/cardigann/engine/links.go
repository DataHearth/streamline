package engine

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/datahearth/streamline/internal/cardigann"
)

var (
	// A name that is no Go identifier is read through index, whose quotes the
	// JSON of a definition escapes.
	configRef = regexp.MustCompile(`\.Config(?:\.(\w+)| \\?"([^"\\]+))`)
	resultRef = regexp.MustCompile(`\.Result(?:\.(\w+)| \\?"([^"\\]+))`)
)

// refs lists the names re finds in text.
func refs(re *regexp.Regexp, text string) []string {
	found := re.FindAllStringSubmatch(text, -1)
	out := make([]string, 0, len(found))
	for _, m := range found {
		out = append(out, m[1]+m[2])
	}
	return out
}

// linkPart is what a selector does to the text it finds, which can move a link
// to another host. Where on the page it finds it is left out.
type linkPart struct {
	Text    *cardigann.Str                      `json:"text,omitempty"`
	Default *cardigann.Str                      `json:"default,omitempty"`
	Case    cardigann.OrderedMap[cardigann.Str] `json:"case,omitempty"`
	Filters []cardigann.Filter                  `json:"filters,omitempty"`
}

// linkParts is how a definition builds the links it downloads from: the
// download and magnet fields of a search row, any field these read, the filters
// run on the whole page, and the selectors run on a release's.
func linkParts(def *cardigann.Definition) (string, error) {
	// These rewrite the results page before any link is read off it.
	parts := []linkPart{{Filters: def.Search.PreprocessingFilters}}
	add := func(s cardigann.Selector) {
		parts = append(parts, linkPart{s.Text, s.Default, s.Case, s.Filters})
	}
	if d := def.Download; d != nil {
		for _, s := range d.Selectors {
			add(s)
		}
		if d.Before != nil && d.Before.PathSelector != nil {
			parts = append(parts, linkPart{Filters: d.Before.PathSelector.Filters})
		}
	}
	wanted := []string{"download", "magnet"}
	for i := 0; i < len(wanted); i++ {
		for _, f := range def.Search.Fields {
			if fieldName(f.Key) != wanted[i] {
				continue
			}
			add(f.Value)
			raw, err := json.Marshal(parts[len(parts)-1])
			if err != nil {
				return "", err
			}
			for _, name := range refs(resultRef, string(raw)) {
				if !slices.Contains(wanted, name) {
					wanted = append(wanted, name)
				}
			}
		}
	}
	raw, err := json.Marshal(parts)
	return string(raw), err
}

// fieldName is the name a search field is stored under, without the modifiers
// its key may carry ("title|append").
func fieldName(key string) string {
	name, _, _ := strings.Cut(key, "|")
	return name
}

// LinkRecipe is how a definition builds the links it downloads from under
// these settings, to compare with another version's: a filter can put a host
// in front of a link without naming a URL.
func LinkRecipe(
	def *cardigann.Definition,
	settings map[string]string,
) (string, error) {
	parts, err := linkParts(def)
	if err != nil {
		return "", err
	}
	return recipe(def, settings, parts)
}

// PathRecipe is the paths a definition sends requests to under these settings,
// to compare with another version's where Endpoints cannot read their hosts.
func PathRecipe(
	def *cardigann.Definition,
	settings map[string]string,
) (string, error) {
	var text strings.Builder
	for _, p := range requestPaths(def) {
		text.WriteString(p.name + ": " + p.text + "\n")
	}
	return recipe(def, settings, text.String())
}

// recipe is a text of def with the value of each setting it reads.
func recipe(
	def *cardigann.Definition,
	settings map[string]string,
	text string,
) (string, error) {
	config, err := Config(def, settings)
	if err != nil {
		return "", err
	}
	used := map[string]string{}
	for _, name := range refs(configRef, text) {
		used[name] = config[name]
	}
	raw, err := json.Marshal(used)
	return text + string(raw), err
}
