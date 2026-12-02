package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/chrismoussounda/mbongo/internal/faults"
)

type spec struct {
	Info       struct{ Version string }
	Paths      map[string]map[string]json.RawMessage
	Components struct {
		Schemas map[string]struct {
			Enum       []string            `json:"enum"`
			Operations map[string][]string `json:"x-mbongo-operations"`
		}
	}
}

func readSpec(t *testing.T) spec {
	t.Helper()
	raw, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var s spec
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOpenAPIListsEveryRoute(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	route := regexp.MustCompile(`HandleFunc\("([A-Z]+) (/_mbongo/[^"]+)"`)
	var served []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range route.FindAllStringSubmatch(string(src), -1) {
			served = append(served, m[1]+" "+m[2])
		}
	}
	var documented []string
	for path, ops := range readSpec(t).Paths {
		for method := range ops {
			documented = append(documented, strings.ToUpper(method)+" "+path)
		}
	}
	slices.Sort(served)
	slices.Sort(documented)
	if len(served) == 0 || !slices.Equal(served, documented) {
		t.Fatalf("docs/openapi.json is out of step with the routes\nserved:     %v\ndocumented: %v", served, documented)
	}
}

func TestOpenAPIFaultsAndOperations(t *testing.T) {
	schemas := readSpec(t).Components.Schemas
	if got := schemas["Fault"].Enum; !slices.Equal(got, faults.Faults) {
		t.Errorf("Fault enum %v, faults.Faults %v", got, faults.Faults)
	}
	op := schemas["Operation"]
	var all []string
	for operator, want := range faults.Operations {
		if got := op.Operations[operator]; !slices.Equal(got, want) {
			t.Errorf("%s operations %v, faults.Operations %v", operator, got, want)
		}
		all = append(all, want...)
	}
	if len(op.Operations) != len(faults.Operations) {
		t.Errorf("operators %v, faults.Operations has %d", op.Operations, len(faults.Operations))
	}
	slices.Sort(all)
	got := slices.Clone(op.Enum)
	slices.Sort(got)
	if !slices.Equal(got, slices.Compact(all)) {
		t.Errorf("Operation enum %v, every operator's %v", got, slices.Compact(all))
	}
}

// The spec's version follows the newest release, so a release that changes the API updates it.
func TestOpenAPIVersion(t *testing.T) {
	changelog, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^## (\d+\.\d+\.\d+)`).FindSubmatch(changelog)
	if m == nil {
		t.Fatal("no version in CHANGELOG.md")
	}
	if got := readSpec(t).Info.Version; got != string(m[1]) {
		t.Fatalf("docs/openapi.json version %s, CHANGELOG.md %s", got, m[1])
	}
}
