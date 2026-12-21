package alertsapi

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// collectKindConstants parses Go source and returns the values of every
// constant whose name starts with "Kind". rules.go's Kind* block is the real
// input; the tests below also feed it synthetic sources to prove it catches
// drift.
func collectKindConstants(filename string, source []byte) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), filename, source, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filename, err)
	}
	kinds := []string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range values.Names {
				if !strings.HasPrefix(name.Name, "Kind") {
					continue
				}
				if i >= len(values.Values) {
					return nil, fmt.Errorf("%s: Kind constant %s has no literal value", filename, name.Name)
				}
				lit, ok := values.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return nil, fmt.Errorf("%s: Kind constant %s is not a string literal", filename, name.Name)
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					return nil, fmt.Errorf("%s: Kind constant %s: %w", filename, name.Name, err)
				}
				kinds = append(kinds, value)
			}
		}
	}
	return kinds, nil
}

// checkMuteKinds compares the Kind* constant values declared in rules.go with
// the alertKinds mute list in silences.go and returns one actionable problem
// per drift: a declared kind missing from the list (it can never be silenced or
// acknowledged), a list entry that is not a declared kind (stray or typo), or a
// kind listed twice.
func checkMuteKinds(declared, mutes []string) []string {
	declaredSet := make(map[string]bool, len(declared))
	for _, kind := range declared {
		declaredSet[kind] = true
	}
	mutedSet := make(map[string]bool, len(mutes))
	counts := make(map[string]int, len(mutes))
	for _, kind := range mutes {
		mutedSet[kind] = true
		counts[kind]++
	}

	problems := []string{}
	for _, kind := range declared {
		if !mutedSet[kind] {
			problems = append(problems, fmt.Sprintf(
				"kind %q is a Kind* constant in rules.go but is missing from alertKinds in silences.go: a kind missing there can never be silenced or acknowledged", kind))
		}
	}
	seen := make(map[string]bool, len(mutes))
	for _, kind := range mutes {
		if seen[kind] {
			continue
		}
		seen[kind] = true
		if !declaredSet[kind] {
			problems = append(problems, fmt.Sprintf(
				"alertKinds in silences.go lists %q, which is not a Kind* constant in rules.go: remove the stray entry or declare the constant", kind))
		}
	}
	duplicates := []string{}
	for kind, count := range counts {
		if count > 1 {
			duplicates = append(duplicates, kind)
		}
	}
	sort.Strings(duplicates)
	for _, kind := range duplicates {
		problems = append(problems, fmt.Sprintf(
			"alertKinds in silences.go lists %q %d times: keep exactly one entry per kind", kind, counts[kind]))
	}
	return problems
}

// TestMuteKindsMatchKindConstants is the source guard for the mute list: every
// Kind* constant in rules.go must be in alertKinds, every alertKinds entry must
// be a declared constant, and no kind may be listed twice. Adding a rule kind
// without adding it to the mute list now fails here instead of shipping a kind
// that can never be silenced or acknowledged.
func TestMuteKindsMatchKindConstants(t *testing.T) {
	source, err := os.ReadFile("rules.go")
	if err != nil {
		t.Fatalf("read rules.go: %v", err)
	}
	declared, err := collectKindConstants("rules.go", source)
	if err != nil {
		t.Fatalf("collect Kind* constants: %v", err)
	}
	if len(declared) == 0 {
		t.Fatal("no Kind* constants found in rules.go: the guard is not parsing the constants")
	}
	for _, problem := range checkMuteKinds(declared, alertKinds) {
		t.Error(problem)
	}
}

// TestKindGuardFailsOnDrift proves the guard fails on real drift, not only
// passes today: a synthetic source with an extra Kind constant is reported as
// missing from the mute list, a stray mute entry is reported, and a duplicated
// mute entry fails the duplicate check.
func TestKindGuardFailsOnDrift(t *testing.T) {
	declared, err := collectKindConstants("drift.go", []byte(`package alertsapi

const (
	KindDiskUsage = "disk_usage"
	KindPoolUsage = "pool_usage"
)
`))
	if err != nil {
		t.Fatalf("collect synthetic source: %v", err)
	}
	if len(declared) != 2 || declared[0] != KindDiskUsage || declared[1] != KindPoolUsage {
		t.Fatalf("declared = %v, want [%s %s]", declared, KindDiskUsage, KindPoolUsage)
	}

	problems := checkMuteKinds(declared, []string{KindDiskUsage})
	if len(problems) != 1 || !strings.Contains(problems[0], KindPoolUsage) ||
		!strings.Contains(problems[0], "rules.go") || !strings.Contains(problems[0], "alertKinds") {
		t.Fatalf("missing kind problems = %v, want one naming %q and both places", problems, KindPoolUsage)
	}

	problems = checkMuteKinds(declared, []string{KindDiskUsage, KindPoolUsage, "not_a_kind"})
	if len(problems) != 1 || !strings.Contains(problems[0], "not_a_kind") {
		t.Fatalf("stray entry problems = %v, want one naming not_a_kind", problems)
	}

	problems = checkMuteKinds(declared, []string{KindDiskUsage, KindDiskUsage, KindPoolUsage})
	if len(problems) != 1 || !strings.Contains(problems[0], KindDiskUsage) || !strings.Contains(problems[0], "2 times") {
		t.Fatalf("duplicate problems = %v, want one naming %q twice", problems, KindDiskUsage)
	}

	if problems := checkMuteKinds(declared, []string{KindDiskUsage, KindPoolUsage}); len(problems) != 0 {
		t.Fatalf("problems = %v, want none for the complete mute list", problems)
	}
}
