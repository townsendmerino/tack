package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/townsendmerino/tack/tools/gate"
)

// checkGitIsolation fails a package whose test files pass "git" to a call and whose TestMain does not call
// testgit.Isolate. Every file counts, whatever its build constraints. It cannot see git run only by the code under
// test, so such a package calls Isolate without being asked to.
func checkGitIsolation(root string, touched bool) []gate.Cell {
	if !touched {
		return nil
	}
	cell := gate.Cell{Name: "tests/git-isolated"}
	bad, err := unisolated(root)
	switch {
	case err != nil:
		cell.Outcome, cell.Detail = gate.Inconclusive, err.Error()
	case len(bad) > 0:
		cell.Outcome = gate.Fail
		cell.Detail = "tests run git, and no TestMain calls testgit.Isolate() (internal/testgit) in:\n" + strings.Join(bad, "\n")
	default:
		cell.Outcome = gate.OK
	}
	return []gate.Cell{cell}
}

// unisolated lists, relative to root and sorted, the directories checkGitIsolation fails.
func unisolated(root string) ([]string, error) {
	runsGit, isolated := map[string]bool{}, map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == root {
				return nil
			}
			if n := d.Name(); n == "testdata" || n == "vendor" || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir // another module
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		dir, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && slices.ContainsFunc(c.Args, isGit) {
				runsGit[dir] = true
			}
			return true
		})
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "TestMain" && callsIsolate(fn) {
				isolated[dir] = true
			}
		}
		return nil
	})
	var bad []string
	for dir := range runsGit {
		if !isolated[dir] {
			bad = append(bad, filepath.ToSlash(dir))
		}
	}
	slices.Sort(bad)
	return bad, err
}

func isGit(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	s, err := strconv.Unquote(lit.Value)
	return err == nil && s == "git"
}

func callsIsolate(fn *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fn, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if x, ok := s.X.(*ast.Ident); ok && x.Name == "testgit" && s.Sel.Name == "Isolate" {
				found = true
			}
		}
		return !found
	})
	return found
}
