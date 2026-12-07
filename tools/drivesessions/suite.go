package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// conversation is one scripted session: a repository at a pinned commit, and the prompts a person would type, in order.
type conversation struct {
	Name    string
	Repo    string // a local git repository, cloned (never touched) for the session's workspace
	Rev     string // the commit the workspace is checked out at
	Prompts []string
}

// parseSuite reads a suite file. A line "== NAME" starts a conversation; "repo PATH" and "rev COMMIT" set its
// repository and commit; every other non-empty line is one prompt, a turn of its own. Lines starting with # are
// comments. A leading ~/ in a path is the home directory.
func parseSuite(text string) ([]conversation, error) {
	var out []conversation
	names := map[string]bool{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if name, ok := strings.CutPrefix(line, "== "); ok {
			name = strings.TrimSpace(name)
			if name == "" || strings.ContainsAny(name, `/\ `) || names[name] {
				return nil, fmt.Errorf("line %d: a conversation needs a unique name with no spaces or slashes: %q", i+1, name)
			}
			names[name] = true
			out = append(out, conversation{Name: name})
			continue
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("line %d: before the first \"== NAME\"", i+1)
		}
		c := &out[len(out)-1]
		if v, ok := strings.CutPrefix(line, "repo "); ok {
			c.Repo = expandHome(strings.TrimSpace(v))
		} else if v, ok := strings.CutPrefix(line, "rev "); ok {
			c.Rev = strings.TrimSpace(v)
		} else {
			c.Prompts = append(c.Prompts, line)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no conversations")
	}
	for _, c := range out {
		if c.Repo == "" || c.Rev == "" || len(c.Prompts) == 0 {
			return nil, fmt.Errorf("conversation %s needs a repo, a rev and at least one prompt", c.Name)
		}
	}
	return out, nil
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}
