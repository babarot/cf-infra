package internal_test

import (
	"os/exec"
	"strings"
	"testing"
)

// layers is the package layering of cf-infra:
// a package may import only internal packages of a lower layer. gh-infra
// keeps the same rule in AGENTS.md without a test; this test enforces it.
var layers = map[string]int{
	"cf": 1, "ui": 1,
	"manifest": 2, "write": 2,
	"resolve": 3, "dns": 3, "zonesetting": 3, "access": 3, "tunnel": 3, "r2": 3, "d1": 3, "worker": 3, "importer": 4,
	"infra": 5,
}

// testOnly packages may be imported by tests only, and by the demo
// recordings' program, which lives outside internal/.
var testOnly = map[string]bool{"cffake": true}

func TestPackageLayers(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", `{{.ImportPath}} {{join .Imports " "}}`, "github.com/babarot/cf-infra/internal/...").Output()
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "github.com/babarot/cf-infra/internal/"
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		pkg, ok := strings.CutPrefix(fields[0], prefix)
		if !ok || testOnly[pkg] {
			continue
		}
		layer, known := layers[pkg]
		if !known {
			t.Errorf("package %s has no layer; add it to the table", pkg)
			continue
		}
		for _, imp := range fields[1:] {
			dep, ok := strings.CutPrefix(imp, prefix)
			if !ok {
				continue
			}
			if testOnly[dep] {
				t.Errorf("%s imports %s, which only tests may import", pkg, dep)
				continue
			}
			if layers[dep] >= layer {
				t.Errorf("%s (layer %d) imports %s (layer %d); imports go to lower layers only", pkg, layer, dep, layers[dep])
			}
		}
	}
}
