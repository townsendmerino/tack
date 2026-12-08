package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
)

// minCutAnswer is the length a reply cut at max_tokens needs to count as an answer
// (docs/measurements/model-screen-preregistration-2026-12-08.md, "Measure").
const minCutAnswer = 1000

// answer is one prompt's reply: the last assistant message before the next user message.
type answer struct {
	Prompt   string
	Text     string
	Stop     string
	Answered bool
}

// answers reads a session's events.jsonl and returns one answer per user message, in order. A prompt answered is one
// whose last reply ended end_turn, or max_tokens with at least minCutAnswer characters of text; a turn cancelled before
// any reply has Stop "".
func answers(eventsPath string) ([]answer, error) {
	f, err := os.Open(eventsPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []answer
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var ev struct {
			Type    string `json:"type"`
			Payload struct {
				StopReason string `json:"stop_reason"`
				Content    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, fmt.Errorf("%s: %w", eventsPath, err)
		}
		switch ev.Type {
		case "user.message":
			var b strings.Builder
			for _, c := range ev.Payload.Content {
				b.WriteString(c.Text)
			}
			out = append(out, answer{Prompt: b.String()})
		case "assistant.message":
			if len(out) == 0 {
				continue
			}
			var b strings.Builder
			for _, c := range ev.Payload.Content {
				if c.Type == "text" {
					b.WriteString(c.Text)
				}
			}
			a := &out[len(out)-1]
			a.Text, a.Stop = b.String(), ev.Payload.StopReason
			a.Answered = a.Stop == "end_turn" || a.Stop == "max_tokens" && len(a.Text) >= minCutAnswer
		}
	}
	return out, sc.Err()
}

var (
	fence      = regexp.MustCompile("(?s)```.*?(```|$)")
	inlineCode = regexp.MustCompile("`([^`\n]+)`")
	lineSuffix = regexp.MustCompile(`:[0-9][0-9,\-–~]*$`)
	identRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)
)

// sourceExts are the extensions that make a span a path even without a slash.
var sourceExts = []string{".go", ".py", ".ts", ".js", ".rs", ".c", ".h", ".swift", ".md", ".toml", ".json", ".yaml", ".yml",
	".sh", ".mod", ".sum", ".txt", ".proto", ".sql"}

// span kinds.
const (
	kindPath  = "path"
	kindIdent = "identifier"
)

// spans is the code names text puts in inline backticks, as (kind, key) pairs: fenced blocks are left out. A span
// with a space is an expression or a command, not a name, and is skipped; so is a word with no sign of being code.
func spans(text string) [][2]string {
	text = fence.ReplaceAllString(text, "")
	var out [][2]string
	for _, m := range inlineCode.FindAllStringSubmatch(text, -1) {
		if k, key := classify(m[1]); k != "" {
			out = append(out, [2]string{k, key})
		}
	}
	return out
}

// classify says whether s is a path or an identifier, and the key to look up, or "" to skip it.
//   - A path contains "/" or ends in a source extension; a trailing ":line" or ":line-line" is dropped, as is "./".
//   - An identifier matches identRE, has at least 4 characters, and has an upper-case letter, a digit, "_" or "."; a
//     trailing "()" is dropped. A plain lower-case word ("search") is skipped: it would be found anywhere.
func classify(s string) (string, string) {
	s = strings.TrimSpace(strings.Trim(strings.TrimSpace(s), ".,;:"))
	if s == "" || strings.ContainsAny(s, " \t") || strings.HasPrefix(s, "-") {
		return "", ""
	}
	s = strings.TrimSuffix(s, "()")
	if p := lineSuffix.ReplaceAllString(s, ""); strings.Contains(p, "/") || slices.Contains(sourceExts, path.Ext(p)) {
		return kindPath, strings.TrimPrefix(strings.TrimSuffix(p, "/"), "./")
	}
	if len(s) < 4 || !identRE.MatchString(s) || !strings.ContainsAny(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.") {
		return "", ""
	}
	return kindIdent, s
}

// repo answers whether a key occurs in a git repository at one revision.
type repo struct {
	dir, rev string
	files    []string
	seen     map[string]bool
}

func openRepo(dir, rev string) (*repo, error) {
	out, err := exec.Command("git", "-C", dir, "ls-tree", "-r", "--name-only", rev).Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-tree %s at %s: %w", dir, rev, err)
	}
	return &repo{dir: dir, rev: rev, files: strings.Split(strings.TrimSpace(string(out)), "\n"), seen: map[string]bool{}}, nil
}

// grounded reports whether a span of kind with key occurs at the revision.
//   - A path is grounded when a tracked file or directory is it or ends in "/"+it, or, failing that, when its text
//     occurs in a tracked file (an import path).
//   - An identifier is grounded when each of its dot-separated parts occurs as a whole word in a tracked file, so
//     "Index.searchCore" matches a method declared "func (ix *Index) searchCore".
func (r *repo) grounded(kind, key string) (bool, error) {
	if kind == kindPath {
		for _, f := range r.files {
			if f == key || strings.HasSuffix(f, "/"+key) || strings.HasPrefix(f, key+"/") || strings.Contains(f, "/"+key+"/") {
				return true, nil
			}
		}
		return r.grep(key, false)
	}
	for part := range strings.SplitSeq(key, ".") {
		if part == "" {
			continue
		}
		ok, err := r.grep(part, true)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// prime looks up every key of every span in one pass over the revision's blobs, so grounded then reads the answers
// from seen instead of searching the revision once per name. A word is found when a maximal run of [A-Za-z0-9_] in a
// text blob equals it, as git grep -w matches; a literal when a text blob contains it. A blob with a NUL byte in its
// first 8000 is binary and is skipped, as git grep skips it.
func (r *repo) prime(all [][2]string) error {
	words, literals := map[string]bool{}, map[string]bool{}
	for _, sp := range all {
		if sp[0] == kindPath {
			literals[sp[1]] = false
			continue
		}
		for part := range strings.SplitSeq(sp[1], ".") {
			if part != "" {
				words[part] = false
			}
		}
	}
	if len(words)+len(literals) == 0 {
		return nil
	}
	cmd := exec.Command("git", "-C", r.dir, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("git cat-file: %w", err)
	}
	go func() {
		w := bufio.NewWriter(in)
		for _, f := range r.files {
			fmt.Fprintf(w, "%s:%s\n", r.rev, f)
		}
		w.Flush()
		in.Close()
	}()
	br := bufio.NewReaderSize(out, 1<<20)
	var blob []byte
	for range r.files {
		hdr, err := br.ReadString('\n')
		if err != nil {
			return fmt.Errorf("git cat-file: %w", err)
		}
		f := strings.Fields(hdr)
		if len(f) != 3 {
			continue // "<name> missing": a submodule entry has no blob
		}
		var size int
		if _, err := fmt.Sscan(f[2], &size); err != nil {
			return fmt.Errorf("git cat-file header %q: %w", hdr, err)
		}
		blob = slices.Grow(blob[:0], size+1)[:size+1]
		if _, err := io.ReadFull(br, blob); err != nil {
			return fmt.Errorf("git cat-file: %w", err)
		}
		text := blob[:size]
		if f[1] != "blob" || bytes.IndexByte(text[:min(size, 8000)], 0) >= 0 {
			continue
		}
		for l, ok := range literals {
			if !ok && bytes.Contains(text, []byte(l)) {
				literals[l] = true
			}
		}
		for i := 0; i < len(text); {
			if !isWordByte(text[i]) {
				i++
				continue
			}
			j := i
			for j < len(text) && isWordByte(text[j]) {
				j++
			}
			if ok, want := words[string(text[i:j])]; want && !ok {
				words[string(text[i:j])] = true
			}
			i = j
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("git cat-file: %w", err)
	}
	for w, ok := range words {
		r.seen[fmt.Sprint(true, w)] = ok
	}
	for l, ok := range literals {
		r.seen[fmt.Sprint(false, l)] = ok
	}
	return nil
}

func isWordByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// grep reports whether s occurs in a tracked file at the revision, as a whole word when word is set.
func (r *repo) grep(s string, word bool) (bool, error) {
	k := fmt.Sprint(word, s)
	if v, ok := r.seen[k]; ok {
		return v, nil
	}
	args := []string{"-C", r.dir, "grep", "-q", "-F"}
	if word {
		args = append(args, "-w")
	}
	err := exec.Command("git", append(args, "-e", s, r.rev)...).Run()
	var found bool
	switch e := err.(type) {
	case nil:
		found = true
	case *exec.ExitError:
		if e.ExitCode() != 1 {
			return false, fmt.Errorf("git grep %q: %w", s, err)
		}
	default:
		return false, fmt.Errorf("git grep %q: %w", s, err)
	}
	r.seen[k] = found
	return found, nil
}

// grade is one conversation's figures.
type grade struct {
	Name       string   `json:"name"`
	Prompts    int      `json:"prompts"`
	Answered   int      `json:"answered"`
	Spans      int      `json:"spans"`
	Grounded   int      `json:"grounded"`
	Ungrounded []string `json:"ungrounded"`
}

// gradeConversation grades the answered prompts of one conversation's events against r. A prompt whose 1-based number
// is in unscored counts toward answered, and its names are not graded: a plan's new names are meant not to exist yet.
func gradeConversation(name, eventsPath string, r *repo, unscored map[int]bool) (grade, error) {
	g := grade{Name: name, Ungrounded: []string{}}
	as, err := answers(eventsPath)
	if err != nil {
		return g, err
	}
	g.Prompts = len(as)
	var all [][2]string
	for i, a := range as {
		if a.Answered && !unscored[i+1] {
			all = append(all, spans(a.Text)...)
		}
	}
	if err := r.prime(all); err != nil {
		return g, err
	}
	for i, a := range as {
		if !a.Answered {
			continue
		}
		g.Answered++
		if unscored[i+1] {
			continue
		}
		for _, sp := range spans(a.Text) {
			ok, err := r.grounded(sp[0], sp[1])
			if err != nil {
				return g, err
			}
			g.Spans++
			if ok {
				g.Grounded++
			} else {
				g.Ungrounded = append(g.Ungrounded, sp[1])
			}
		}
	}
	return g, nil
}
