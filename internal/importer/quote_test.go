package importer

import (
	"testing"

	"go.yaml.in/yaml/v4"
)

func TestQuoteReadsBack(t *testing.T) {
	for _, s := range []string{
		"plain", "@", "a@example.com", "@home", "on", "Off", "yes", "null", "~", "1.2", "12", "0x1f", "1e3",
		"http://localhost:3000", "a: b", "trailing:", "#x", "a #b", "a, b", "{x}", "[x]", "*", "/docs/*", "&a", "!t",
		"-x", "? q", "%x", "`x", `"quoted"`, `"v=spf1 ~all"`, "it's", "back\\slash", " lead", "trail ", "", "tab\there", "line\nbreak",
		"naïve café", "2001:db8::1",
	} {
		q := quote(s)
		for _, doc := range []string{"v: " + q, "{ v: " + q + " }", "- { v: " + q + " }"} {
			var got any
			if err := yaml.Unmarshal([]byte(doc), &got); err != nil {
				t.Errorf("%q as %s: %v", s, doc, err)
				continue
			}
			var v any
			switch g := got.(type) {
			case map[string]any:
				v = g["v"]
			case []any:
				m, _ := g[0].(map[string]any)
				v = m["v"]
			}
			if v != s {
				t.Errorf("%q written as %s reads back as %#v", s, q, v)
			}
		}
	}
}
