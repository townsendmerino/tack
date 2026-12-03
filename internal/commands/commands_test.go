package commands

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// faults lists what is wrong with a table: a row without a name, help or a way to run it, a name used twice, a key used twice
// within a scope or with Global, and a Transcript key that is also a Question key, in either case.
func faults(table []Command) []string {
	var out []string
	names := map[string]bool{}
	for i, c := range table {
		if c.Name == "" || c.Help == "" || !c.Slash && len(c.Keys) == 0 {
			out = append(out, fmt.Sprintf("row %d (%q) lacks a name, help or a way to run it", i, c.Name))
		}
		if names[c.Name] {
			out = append(out, c.Name+" is there twice")
		}
		names[c.Name] = true
		for _, o := range table[:i] {
			scopes := []Scope{c.Scope, o.Scope}
			if c.Scope != o.Scope && !slices.Contains(scopes, Global) && !(slices.Contains(scopes, Question) && slices.Contains(scopes, Transcript)) {
				continue
			}
			for _, k := range c.Keys {
				if slices.ContainsFunc(o.Keys, func(ok string) bool { return strings.EqualFold(k, ok) }) {
					out = append(out, k+" is both "+o.Name+" and "+c.Name)
				}
			}
		}
	}
	return out
}

// TestTheTableHasNoFaults: the table is sound, and faults finds each kind of fault in one that is not.
func TestTheTableHasNoFaults(t *testing.T) {
	if f := faults(All()); len(f) > 0 {
		t.Errorf("the table:\n%s", strings.Join(f, "\n"))
	}
	for name, bad := range map[string]Command{
		"a transcript key that answers a question": {Name: "x", Help: "x", Scope: Transcript, Keys: []string{"a"}},
		"the same in upper case":                   {Name: "x", Help: "x", Scope: Transcript, Keys: []string{"A"}},
		"a key used twice in a scope":              {Name: "x", Help: "x", Scope: Session, Keys: []string{"Esc"}},
		"a global key used in a scope":             {Name: "x", Help: "x", Scope: Question, Keys: []string{"Ctrl+C"}},
		"a name used twice":                        {Name: "help", Help: "x", Scope: Global, Slash: true},
		"no help":                                  {Name: "x", Scope: Global, Slash: true},
		"no way to run it":                         {Name: "x", Help: "x", Scope: Global},
	} {
		if len(faults(append(All(), bad))) != 1 {
			t.Errorf("%s: faults %q, want one", name, faults(append(All(), bad)))
		}
	}
}
