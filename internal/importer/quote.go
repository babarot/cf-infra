package importer

import (
	"encoding/json"
	"strings"

	"go.yaml.in/yaml/v4"
)

// quote writes a string scalar that reads back as the same string, in a
// block or a flow mapping. A plain scalar is kept when YAML reads it back
// as that string and it holds nothing a flow mapping gives a meaning to;
// otherwise it is written double-quoted, in JSON's form, which YAML reads.
func quote(s string) string {
	if s != "" && !strings.ContainsAny(s, ",[]{}#&*!|>'\"\\") && !strings.ContainsAny(s[:1], "@`%-?") && strings.TrimSpace(s) == s &&
		!strings.Contains(s, ": ") && !strings.HasSuffix(s, ":") && !yaml11[strings.ToLower(s)] {
		if readsBack("v: "+s, s) && readsBack("{ v: "+s+" }", s) {
			return s
		}
	}
	b, _ := json.Marshal(s)
	return string(b)
}

func readsBack(doc, want string) bool {
	var m map[string]any
	if yaml.Unmarshal([]byte(doc), &m) != nil {
		return false
	}
	got, ok := m["v"].(string)
	return ok && got == want
}

// yaml11 are the words YAML 1.1 reads as booleans or null. YAML 1.2 reads
// them as strings, but other tools that read the manifests may not.
var yaml11 = map[string]bool{
	"y": true, "n": true, "yes": true, "no": true, "on": true, "off": true,
	"true": true, "false": true, "null": true, "~": true,
}
