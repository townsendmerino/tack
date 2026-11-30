package loop

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// ShellWrites reports whether a shell command changes a file in the workspace: a redirect that writes to a path, or a
// program that rewrites files in place. It reads the command's text, not its effect, so it counts a write a command
// would have made even if the command then failed. A command that does not parse counts as a write, so a reader
// errs toward a change rather than against one. Config.Handoff and tools/replayhandoff both use it, so the replay
// measures the rule that runs. Writes under /dev and /tmp are outside the workspace and do not count.
func ShellWrites(cmd string) bool {
	if strings.TrimSpace(cmd) == "" {
		return false
	}
	prog, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return true
	}
	writes := false
	syntax.Walk(prog, func(node syntax.Node) bool {
		if writes {
			return false
		}
		switch n := node.(type) {
		case *syntax.Redirect:
			if redirectWrites(n) {
				writes = true
			}
		case *syntax.CallExpr:
			words := make([]string, 0, len(n.Args))
			for _, w := range n.Args {
				words = append(words, literal(w))
			}
			if callWrites(words) {
				writes = true
			}
		}
		return !writes
	})
	return writes
}

func redirectWrites(r *syntax.Redirect) bool {
	switch r.Op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.RdrClob, syntax.AppClob,
		syntax.RdrAll, syntax.RdrAllClob, syntax.AppAll, syntax.AppAllClob:
	case syntax.DplOut: // >&2 duplicates a descriptor; >& file writes one
		t := literal(r.Word)
		if t == "-" || strings.Trim(t, "0123456789") == "" {
			return false
		}
	default:
		return false
	}
	return workspacePath(literal(r.Word))
}

// workspacePath reports whether a write target may be inside the workspace. An empty target is a word the replay
// cannot read (a variable, a substitution), which counts.
func workspacePath(p string) bool {
	if p == "" {
		return true
	}
	c := path.Clean(p)
	return c != "/dev" && !strings.HasPrefix(c, "/dev/") && c != "/tmp" && !strings.HasPrefix(c, "/tmp/")
}

// sedInPlace and perlInPlace match a flag cluster that turns on in-place editing (-i, -Ei, -pi.bak), and not a flag
// whose argument happens to hold an i (perl -Mstrict).
var (
	sedInPlace  = regexp.MustCompile(`^-[nEsrzu]*i`)
	perlInPlace = regexp.MustCompile(`^-[lnpaws0-9]*i`)
)

func callWrites(words []string) bool {
	if len(words) == 0 {
		return false
	}
	args := words[1:]
	hasFlag := func(pred func(string) bool) bool {
		for _, a := range args {
			if strings.HasPrefix(a, "-") && pred(a) {
				return true
			}
		}
		return false
	}
	operands := func() []string {
		var out []string
		for _, a := range args {
			if !strings.HasPrefix(a, "-") {
				out = append(out, a)
			}
		}
		return out
	}
	switch path.Base(words[0]) {
	case "sed":
		return hasFlag(func(a string) bool {
			return a == "--in-place" || strings.HasPrefix(a, "--in-place=") || sedInPlace.MatchString(a)
		})
	case "perl":
		return hasFlag(perlInPlace.MatchString)
	case "tee":
		return slices.ContainsFunc(operands(), workspacePath)
	case "gofmt", "goimports":
		return hasFlag(func(a string) bool { return a == "-w" })
	case "patch", "cp", "mv", "rm", "touch", "truncate", "ln", "install":
		return true
	case "dd":
		for _, a := range args {
			if o, ok := strings.CutPrefix(a, "of="); ok && workspacePath(o) {
				return true
			}
		}
		return false
	case "git":
		for i := 0; i < len(args); i++ {
			a := args[i]
			if a == "-C" || a == "-c" { // the next word is their value, not the subcommand
				i++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			switch a {
			case "apply", "am", "checkout", "restore", "reset", "stash", "mv", "rm":
				return true
			}
			return false
		}
		return false
	case "go":
		ops := operands()
		if len(ops) == 0 {
			return false
		}
		switch ops[0] {
		case "fix", "generate":
			return true
		case "mod":
			return len(ops) > 1 && (ops[1] == "tidy" || ops[1] == "edit" || ops[1] == "vendor")
		}
	}
	return false
}

// shellWord is a word's text when it is made only of literals and quotes; any expansion makes it "".
func literal(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range w.Parts {
		switch pt := p.(type) {
		case *syntax.Lit:
			b.WriteString(pt.Value)
		case *syntax.SglQuoted:
			b.WriteString(pt.Value)
		case *syntax.DblQuoted:
			for _, dp := range pt.Parts {
				lit, ok := dp.(*syntax.Lit)
				if !ok {
					return ""
				}
				b.WriteString(lit.Value)
			}
		default:
			return ""
		}
	}
	return b.String()
}
