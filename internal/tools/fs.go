package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/townsendmerino/tack/internal/server"
)

const (
	readMaxLines    = 200      // a whole-file read over this returns the first screen and a hint (DESIGN §7.3)
	readLeanLines   = 80       // readMaxLines under Options.LeanResults
	maxLineRunes    = 300      // longer lines are cut, in read and grep output
	maxReadBytes    = 10 << 20 // read refuses files larger than this rather than holding them in Workspace
	maxFileBytes    = 2 << 20  // grep skips files larger than this
	globMaxResults  = 200
	grepMaxMatches  = 100
	grepLeanMatches = 30 // grepMaxMatches under Options.LeanResults
)

// readTool reads a file. A whole-file read is cut at lines (readMaxLines, or readLeanLines under LeanResults), with a
// hint; with symbols the hint also says how to list the file's symbols.
type readTool struct {
	symbols bool
	lines   int
}

func (readTool) ReadOnly() bool { return true }
func (t readTool) Spec() server.Tool {
	return server.Tool{Name: "read",
		Description: fmt.Sprintf("Read a file's lines with line numbers. Files over %d lines need offset and limit.", t.max()),
		InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"relative to the repo root"},"offset":{"type":"integer","description":"first line, from 1"},"limit":{"type":"integer"}},"required":["path"]}`)}
}

func (t readTool) Run(ctx context.Context, ws *Workspace, input json.RawMessage) (Result, error) {
	var in struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := decode(input, &in); err != nil {
		return errorf("bad input: %v; read takes path, and optionally offset and limit", err), nil
	}
	p, err := ws.Resolve(in.Path)
	if err != nil {
		return ws.pathError(in.Path, err), nil
	}
	st, err := os.Stat(p)
	if err != nil {
		return ws.pathError(in.Path, err), nil
	}
	if st.IsDir() {
		return errorf("%q is a directory; glob lists its files, such as %s/*", in.Path, strings.TrimSuffix(in.Path, "/")), nil
	}
	if st.Size() > maxReadBytes {
		return errorf("%q is %d bytes, over read's %d-byte limit; search it with grep or inspect slices with bash", in.Path, st.Size(), maxReadBytes), nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return ws.pathError(in.Path, err), nil
	}
	if bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 {
		return errorf("%q is a binary file; read shows text files only", in.Path), nil
	}
	ws.saw(p, string(data))
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(data) == 0 {
		lines = nil
	}
	start := 1
	explicit := in.Offset > 0 || in.Limit > 0
	if in.Offset > 0 {
		start = in.Offset
	}
	if start > len(lines) && len(lines) > 0 {
		return errorf("%s has %d lines; offset %d is past the end", in.Path, len(lines), start), nil
	}
	// render is the read cut at limit lines (0: no cut), with the hint when it is cut.
	render := func(limit int) (string, int) {
		n := len(lines)
		short := !explicit && limit > 0 && len(lines) > limit
		if in.Limit > 0 {
			n = in.Limit
		} else if short {
			n = limit
		}
		end := min(start-1+n, len(lines))
		var b strings.Builder
		for i := start - 1; i < end; i++ {
			fmt.Fprintf(&b, "%6d\t%s\n", i+1, cut(lines[i]))
		}
		if short {
			fmt.Fprintf(&b, "… %s has %d lines; showing 1-%d. Read more with offset and limit.\n", in.Path, len(lines), limit)
			if t.symbols {
				fmt.Fprintf(&b, "symbol with path %q lists its functions and types with their lines.\n", in.Path)
			}
		}
		return b.String(), end
	}
	text, end := render(widened(ctx, t.max())) // the cap, or a wider one (WithWiden)
	r := Result{Text: text}
	if !explicit && widened(ctx, t.max()) != t.max() {
		// Widened: the base-cap view comes from the same pass. Only its lines are sure to be shown; the loop calls
		// ShowWide if it keeps the widened view.
		var baseEnd int
		r.Base, baseEnd = render(t.max())
		ws.showed(p, string(data), start, baseEnd)
		r.ShowWide = func() { ws.showed(p, string(data), start, end) }
	} else {
		ws.showed(p, string(data), start, end)
	}
	return r, nil
}

type globTool struct{}

func (globTool) ReadOnly() bool { return true }
func (globTool) Spec() server.Tool {
	return server.Tool{Name: "glob",
		Description: "List files matching a glob such as **/*.go or internal/*/doc.go.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string","description":"relative to the repo root"}},"required":["pattern"]}`)}
}

func (globTool) Run(ctx context.Context, ws *Workspace, input json.RawMessage) (Result, error) {
	var in struct {
		Pattern string `json:"pattern"`
	}
	if err := decode(input, &in); err != nil || in.Pattern == "" {
		return errorf("bad input: need a pattern, such as **/*.go"), nil
	}
	re, err := globRegexp(in.Pattern)
	if err != nil {
		return errorf("bad pattern %q: %v", in.Pattern, err), nil
	}
	var hits []string
	total := 0
	start, exactFile, ok := globStart(ws, in.Pattern)
	if ok && exactFile != "" {
		if re.MatchString(exactFile) {
			total, hits = 1, []string{exactFile}
		}
	} else if ok {
		err = walk(ctx, ws, start, func(rel string) {
			if re.MatchString(rel) {
				total++
				if len(hits) < globMaxResults {
					hits = append(hits, rel)
				}
			}
		})
		if err != nil {
			return Result{}, err
		}
	}
	if total == 0 {
		return Result{Text: "no files match " + in.Pattern + "; patterns are relative to the repo root, and **/name finds a " +
			"name at any depth", Empty: true}, nil
	}
	out := strings.Join(sortedUnique(hits), "\n") + "\n"
	if total > len(hits) {
		out += fmt.Sprintf("… %d more; narrow the pattern\n", total-len(hits))
	}
	return Result{Text: out}, nil
}

// grepTool searches file contents, stopping at max matches (grepMaxMatches, or grepLeanMatches under LeanResults).
type grepTool struct{ max int }

func (grepTool) ReadOnly() bool { return true }
func (grepTool) Spec() server.Tool {
	return server.Tool{Name: "grep",
		Description: "Search file contents with a Go regular expression. Use for every occurrence of a name.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string","description":"directory or file, relative to the repo root; . for all of it (the default)"},"glob":{"type":"string","description":"only files matching"}},"required":["pattern"]}`)}
}

func (t grepTool) Run(ctx context.Context, ws *Workspace, input json.RawMessage) (Result, error) {
	var in struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Glob    string `json:"glob"`
	}
	if err := decode(input, &in); err != nil || in.Pattern == "" {
		return errorf("bad input: need a pattern, a Go regular expression such as func Name"), nil
	}
	re, err := regexp.Compile(in.Pattern)
	if err != nil {
		return errorf("bad pattern: %v", err), nil
	}
	var only *regexp.Regexp
	if in.Glob != "" {
		if only, err = globRegexp(in.Glob); err != nil {
			return errorf("bad glob %q: %v", in.Glob, err), nil
		}
	}
	start, err := ws.Resolve(in.Path)
	if err != nil {
		return ws.pathError(in.Path, err), nil
	}
	// hits are the matching lines, collected up to one match past limit so truncation across files is always reported.
	type hit struct{ rel, line string }
	var hits []hit
	limit := widened(ctx, t.limit()) // never 0 at the base cap: limit is positive, so only WithWiden's widest level gets here
	if limit == 0 {
		limit = 10 * t.limit()
	}
	search := func(rel string) {
		if (limit > 0 && len(hits) > limit) || (only != nil && !only.MatchString(rel) && !only.MatchString(filepath.Base(rel))) {
			return
		}
		p := filepath.Join(ws.root, rel)
		if st, err := os.Stat(p); err != nil || st.Size() > maxFileBytes {
			return
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 {
			return
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 1<<16), maxFileBytes)
		for n := 1; sc.Scan(); n++ {
			if re.Match(sc.Bytes()) {
				hits = append(hits, hit{rel, fmt.Sprintf("%s:%d:%s\n", rel, n, cut(sc.Text()))})
				if limit > 0 && len(hits) > limit {
					return
				}
			}
		}
	}
	if st, err := os.Stat(start); err == nil && !st.IsDir() {
		if st.Size() > maxFileBytes {
			return errorf("%q is %d bytes, over grep's %d-byte limit; inspect it with bash", in.Path, st.Size(), maxFileBytes), nil
		}
		search(ws.Rel(start))
	} else if err := walkUntil(ctx, ws, start, func(rel string) bool {
		search(rel)
		return limit <= 0 || len(hits) <= limit
	}); err != nil {
		return Result{}, err
	}
	if len(hits) == 0 {
		return Result{Text: "no matches for " + in.Pattern, Empty: true}, nil
	}
	// render shows up to max matching lines (0: all), plus the truncation footer whenever a match past max exists.
	render := func(max int) string {
		var b strings.Builder
		for i, h := range hits {
			if max > 0 && i == max {
				fmt.Fprintf(&b, "… stopped at %d matches; narrow the pattern or the path\n", max)
				break
			}
			b.WriteString(h.line)
		}
		return b.String()
	}
	r := Result{Text: render(limit)}
	if limit != t.limit() {
		r.Base = render(t.limit()) // the same grep at its base cap, from the same pass
	}
	return r, nil
}

// walk calls fn with the workspace-relative path of every unignored regular file under dir, in lexical order, skipping
// skipDir directories, .gitignore matches, secrets and symlinks.
func walk(ctx context.Context, ws *Workspace, dir string, fn func(rel string)) error {
	return walkUntil(ctx, ws, dir, func(rel string) bool {
		fn(rel)
		return true
	})
}

func walkUntil(ctx context.Context, ws *Workspace, dir string, fn func(rel string) bool) error {
	err := walkUnignoredFrom(ws, dir, func(p, rel string, d fs.DirEntry) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || !d.Type().IsRegular() || isSecret(p) {
			return nil
		}
		if !fn(rel) {
			return filepath.SkipAll
		}
		return nil
	})
	if err == filepath.SkipAll {
		return nil
	}
	return err
}

// globStart narrows a slash-containing glob's walk root to its leading literal non-symlink directory segments so an
// explicit pattern targeting an ignored subtree (such as "generated/*.go") inspects that subtree while never following
// symlinks or entering .git. ok is false when a literal segment does not exist or cannot be walked.
func globStart(ws *Workspace, pattern string) (start, exactFile string, ok bool) {
	if !strings.Contains(pattern, "/") {
		return ws.root, "", true
	}
	clean := strings.TrimPrefix(pattern, "./")
	parts := strings.Split(clean, "/")
	cur := ws.root
	for i, seg := range parts {
		if strings.ContainsAny(seg, "*?") {
			return cur, "", true
		}
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." || strings.EqualFold(seg, ".git") {
			return ws.root, "", true
		}
		next := filepath.Join(cur, seg)
		fi, err := os.Lstat(next)
		if err != nil || fi.Mode()&fs.ModeSymlink != 0 {
			return "", "", false
		}
		if i+1 == len(parts) && fi.Mode().IsRegular() {
			if isSecret(next) {
				return "", "", false
			}
			return cur, ws.Rel(next), true
		}
		if !fi.IsDir() {
			return "", "", false
		}
		cur = next
	}
	return cur, "", true
}

// globRegexp compiles a glob over slash-separated relative paths: * and ? stay within a segment, ** spans segments,
// and a pattern with no slash matches the base name at any depth.
func globRegexp(g string) (*regexp.Regexp, error) {
	if !strings.Contains(g, "/") {
		g = "**/" + g
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch {
		case c == '*' && i+1 < len(g) && g[i+1] == '*':
			i++
			if i+1 < len(g) && g[i+1] == '/' {
				i++
				b.WriteString("(?:.*/)?")
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func cut(s string) string {
	r := []rune(s)
	if len(r) <= maxLineRunes {
		return s
	}
	return string(r[:maxLineRunes]) + "…"
}

// max is the lines a read with no range returns: t.lines, or readMaxLines for a zero-valued readTool.
func (t readTool) max() int {
	if t.lines > 0 {
		return t.lines
	}
	return readMaxLines
}

// limit is where grep stops: t.max, or grepMaxMatches for a zero-valued grepTool.
func (t grepTool) limit() int {
	if t.max > 0 {
		return t.max
	}
	return grepMaxMatches
}
