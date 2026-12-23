package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/townsendmerino/tack/internal/config"
)

func serversUsage(w io.Writer) {
	fmt.Fprint(w, `usage:
  tack servers list [-config FILE]
  tack servers add [flags] <name>
  tack servers remove [-config FILE] <name>
  tack servers set-main [-config FILE] <name>
`)
}

func serversListUsage(w io.Writer) {
	fmt.Fprint(w, `usage: tack servers list [-config FILE]

Flags:
  -config FILE    config file (default ~/.config/tack/config.toml)
`)
}

func serversAddUsage(w io.Writer) {
	fmt.Fprint(w, `usage: tack servers add [flags] <name>

Flags:
  -kind KIND          server kind: goinfer-remote (default), openai-remote or goinfer-child
  -url URL            server URL (for goinfer-remote and openai-remote)
  -model ID           model id to request
  -token-file FILE    bearer token file, mode 0600 (absolute or ~/...)
  -on-demand          remote server is tack serve on demand (for goinfer-remote)
  -binary PATH        goinfer-serve path or PATH name (for goinfer-child)
  -model-path FILE    model checkpoint path, absolute or ~/... (for goinfer-child)
  -ctx TOKENS         context window (required for goinfer-child; fallback window for remote servers)
  -backend NAME       backend for goinfer-child (e.g. metal, cuda, cpu; adds -backend NAME to args)
  -args ARG           extra goinfer-serve flag (repeatable, for goinfer-child)
  -allow-devel        allow a development goinfer-serve build (for goinfer-child)
  -fallback SERVER    fallback remote server under memory pressure (for goinfer-child)
  -main               set top-level main = "<name>"
  -config FILE        config file (default ~/.config/tack/config.toml)
`)
}

func serversRemoveUsage(w io.Writer) {
	fmt.Fprint(w, `usage: tack servers remove [-config FILE] <name>

Flags:
  -config FILE    config file (default ~/.config/tack/config.toml)
`)
}

func serversSetMainUsage(w io.Writer) {
	fmt.Fprint(w, `usage: tack servers set-main [-config FILE] <name>

Flags:
  -config FILE    config file (default ~/.config/tack/config.toml)
`)
}

// permuteServerFlags moves flags ahead of positional arguments for fl so flags and positional arguments may appear in
// any order before "--".
func permuteServerFlags(fl *flag.FlagSet, args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(append(flags, "--"), append(pos, args[i+1:]...)...)
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		if strings.ContainsRune(name, '=') || name == "h" || name == "help" {
			continue
		}
		f := fl.Lookup(name)
		if f == nil {
			continue
		}
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, pos...)
}

type serverArgsFlag []string

func (f *serverArgsFlag) String() string { return strings.Join(*f, " ") }

func (f *serverArgsFlag) Set(v string) error {
	if strings.HasPrefix(v, "-") && strings.ContainsAny(v, " \t") {
		*f = append(*f, strings.Fields(v)...)
		return nil
	}
	*f = append(*f, v)
	return nil
}

// serversCmd is `tack servers list|add|remove|set-main` (DESIGN §10).
func serversCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		serversUsage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "help", "-h", "--help":
		serversUsage(stdout)
		return exitOK
	case "list":
		return serversListCmd(args[1:], stdout, stderr)
	case "add":
		return serversAddCmd(args[1:], stdout, stderr)
	case "remove":
		return serversRemoveCmd(args[1:], stdout, stderr)
	case "set-main":
		return serversSetMainCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tack servers: unknown command %q; want list, add, remove or set-main\n", args[0])
		return exitUsage
	}
}

func serversListCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("servers list", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {}
	cfgPath := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			serversListUsage(stdout)
			return exitOK
		}
		serversListUsage(stderr)
		return exitUsage
	}
	if fl.NArg() != 0 {
		fmt.Fprintf(stderr, "tack servers list: unexpected argument %q\n", fl.Arg(0))
		serversListUsage(stderr)
		return exitUsage
	}
	cfg, _, _, err := daemonConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers:", err)
		return exitError
	}
	return printServers(cfg, stdout)
}

func resolveServersCfgPath(cfgFlag string) (string, error) {
	cfgPath := cfgFlag
	if cfgPath == "" {
		p, err := config.Path()
		if err != nil {
			return "", err
		}
		cfgPath = p
	}
	if abs, err := filepath.Abs(cfgPath); err == nil {
		cfgPath = abs
	}
	return cfgPath, nil
}

func serversAddCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("servers add", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {}
	cfgFlag := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	kind := fl.String("kind", config.KindRemote, "server kind: goinfer-remote, openai-remote or goinfer-child")
	url := fl.String("url", "", "server URL (for goinfer-remote and openai-remote)")
	model := fl.String("model", "", "model id to request")
	tokenFile := fl.String("token-file", "", "bearer token file (mode 0600)")
	onDemand := fl.Bool("on-demand", false, "remote server is tack serve on demand")
	binary := fl.String("binary", "", "path to goinfer-serve (for goinfer-child)")
	modelPath := fl.String("model-path", "", "path to model checkpoint (for goinfer-child)")
	ctxSize := fl.Int("ctx", 0, "context window size")
	backend := fl.String("backend", "", "backend for goinfer-child (e.g. metal, cuda, cpu)")
	var extraArgs serverArgsFlag
	fl.Var(&extraArgs, "args", "extra goinfer-serve argument (repeatable, for goinfer-child)")
	allowDevel := fl.Bool("allow-devel", false, "allow a development goinfer-serve build (for goinfer-child)")
	fallback := fl.String("fallback", "", "fallback server name under memory pressure (for goinfer-child)")
	setMain := fl.Bool("main", false, "make this server the main server")
	if err := fl.Parse(permuteServerFlags(fl, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			serversAddUsage(stdout)
			return exitOK
		}
		serversAddUsage(stderr)
		return exitUsage
	}
	if fl.NArg() > 1 {
		fmt.Fprintf(stderr, "tack servers add: unexpected argument %q\n", fl.Arg(1))
		serversAddUsage(stderr)
		return exitUsage
	}
	if fl.NArg() != 1 {
		serversAddUsage(stderr)
		return exitUsage
	}
	name := fl.Arg(0)
	if !validServerName(name) {
		fmt.Fprintf(stderr, "tack servers add: %q is not a valid server name (use letters, digits, - or _)\n", name)
		return exitUsage
	}

	cfgPath, err := resolveServersCfgPath(*cfgFlag)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}

	existing, err := os.ReadFile(cfgPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}
	var implicitMain string
	if err == nil {
		cfg, loadErr := config.LoadSession(cfgPath)
		if loadErr != nil {
			fmt.Fprintln(stderr, "tack servers add:", loadErr)
			return exitError
		}
		if _, dup := cfg.Servers[name]; dup {
			fmt.Fprintf(stderr, "tack servers add: server %q already exists in %s\n", name, cfgPath)
			return exitError
		}
		// If the config had a single server with an implicit main and -main was not passed, keep the existing server main.
		if !*setMain && len(cfg.Servers) == 1 && !hasTopLevelMain(existing) {
			implicitMain = cfg.Main
		}
	}

	var allArgs []string
	if *backend != "" {
		allArgs = append(allArgs, "-backend", *backend)
	}
	allArgs = append(allArgs, extraArgs...)

	base := existing
	switch {
	case *setMain:
		base = setTopLevelMain(base, name)
	case implicitMain != "":
		base = setTopLevelMain(base, implicitMain)
	}

	var block bytes.Buffer
	if len(base) > 0 && !bytes.HasSuffix(base, []byte("\n")) {
		block.WriteByte('\n')
	}
	if len(base) > 0 {
		block.WriteByte('\n')
	}
	fmt.Fprintf(&block, "[servers.%s]\n", name)
	fmt.Fprintf(&block, "kind = %q\n", *kind)
	if *model != "" {
		fmt.Fprintf(&block, "model = %q\n", *model)
	}
	if *url != "" {
		fmt.Fprintf(&block, "url = %q\n", *url)
	}
	if *tokenFile != "" {
		fmt.Fprintf(&block, "token_file = %q\n", *tokenFile)
	}
	if *onDemand {
		fmt.Fprintln(&block, "on_demand = true")
	}
	if *binary != "" {
		fmt.Fprintf(&block, "binary = %q\n", *binary)
	}
	if *modelPath != "" {
		fmt.Fprintf(&block, "model_path = %q\n", *modelPath)
	}
	if *ctxSize != 0 {
		fmt.Fprintf(&block, "ctx = %d\n", *ctxSize)
	}
	if len(allArgs) > 0 {
		quoted := make([]string, len(allArgs))
		for i, a := range allArgs {
			quoted[i] = fmt.Sprintf("%q", a)
		}
		fmt.Fprintf(&block, "args = [%s]\n", strings.Join(quoted, ", "))
	}
	if *allowDevel {
		fmt.Fprintln(&block, "allow_devel = true")
	}
	if *fallback != "" {
		fmt.Fprintf(&block, "fallback = %q\n", *fallback)
	}

	updated := append(slices.Clone(base), block.Bytes()...)
	if _, ok := writeValidatedConfig("tack servers add", cfgPath, updated, stderr); !ok {
		return exitError
	}
	fmt.Fprintf(stdout, "tack servers: added %s (%s) to %s\n", name, *kind, cfgPath)
	return exitOK
}

func serversRemoveCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("servers remove", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {}
	cfgFlag := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if err := fl.Parse(permuteServerFlags(fl, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			serversRemoveUsage(stdout)
			return exitOK
		}
		serversRemoveUsage(stderr)
		return exitUsage
	}
	if fl.NArg() > 1 {
		fmt.Fprintf(stderr, "tack servers remove: unexpected argument %q\n", fl.Arg(1))
		serversRemoveUsage(stderr)
		return exitUsage
	}
	if fl.NArg() != 1 {
		serversRemoveUsage(stderr)
		return exitUsage
	}
	name := fl.Arg(0)

	cfgPath, err := resolveServersCfgPath(*cfgFlag)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers remove:", err)
		return exitError
	}
	existing, err := os.ReadFile(cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers remove:", err)
		return exitError
	}
	cfg, err := config.LoadSession(cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers remove:", err)
		return exitError
	}
	if _, ok := cfg.Servers[name]; !ok {
		fmt.Fprintf(stderr, "tack servers remove: no server named %q in %s\n", name, cfgPath)
		return exitError
	}
	if len(cfg.Servers) == 1 {
		fmt.Fprintf(stderr, "tack servers remove: cannot remove %q: it is the only server in %s (add another server first)\n", name, cfgPath)
		return exitError
	}
	if name == cfg.Main && len(cfg.Servers) > 2 {
		fmt.Fprintf(stderr, "tack servers remove: %q is the main server; run \"tack servers set-main <other>\" before removing it\n", name)
		return exitError
	}

	updated, removed := removeServerBlock(existing, name)
	if !removed {
		fmt.Fprintf(stderr, "tack servers remove: could not locate [servers.%s] table in %s\n", name, cfgPath)
		return exitError
	}
	if name == cfg.Main && len(cfg.Servers) == 2 {
		for other := range cfg.Servers {
			if other != name {
				updated = setTopLevelMain(updated, other)
			}
		}
	}
	if _, ok := writeValidatedConfig("tack servers remove", cfgPath, updated, stderr); !ok {
		return exitError
	}
	fmt.Fprintf(stdout, "tack servers: removed %s from %s\n", name, cfgPath)
	return exitOK
}

func serversSetMainCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("servers set-main", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {}
	cfgFlag := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if err := fl.Parse(permuteServerFlags(fl, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			serversSetMainUsage(stdout)
			return exitOK
		}
		serversSetMainUsage(stderr)
		return exitUsage
	}
	if fl.NArg() > 1 {
		fmt.Fprintf(stderr, "tack servers set-main: unexpected argument %q\n", fl.Arg(1))
		serversSetMainUsage(stderr)
		return exitUsage
	}
	if fl.NArg() != 1 {
		serversSetMainUsage(stderr)
		return exitUsage
	}
	name := fl.Arg(0)

	cfgPath, err := resolveServersCfgPath(*cfgFlag)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers set-main:", err)
		return exitError
	}
	existing, err := os.ReadFile(cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers set-main:", err)
		return exitError
	}
	cfg, err := config.LoadSession(cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers set-main:", err)
		return exitError
	}
	if _, ok := cfg.Servers[name]; !ok {
		fmt.Fprintf(stderr, "tack servers set-main: no server named %q in %s\n", name, cfgPath)
		return exitError
	}
	updated := setTopLevelMain(existing, name)
	if _, ok := writeValidatedConfig("tack servers set-main", cfgPath, updated, stderr); !ok {
		return exitError
	}
	fmt.Fprintf(stdout, "tack servers: main server set to %s in %s\n", name, cfgPath)
	return exitOK
}

// writeValidatedConfig atomically writes updated to cfgPath only after config.LoadSession accepts it, rewriting any
// temporary path in validation errors to cfgPath and warning on stderr if a running daemon holds the old config.
func writeValidatedConfig(cmdName, cfgPath string, updated []byte, stderr io.Writer) (*config.Config, bool) {
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", cmdName, err)
		return nil, false
	}
	tmp, err := os.CreateTemp(filepath.Dir(cfgPath), ".config-*.toml")
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", cmdName, err)
		return nil, false
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(updated); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		fmt.Fprintf(stderr, "%s: %v\n", cmdName, err)
		return nil, false
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		fmt.Fprintf(stderr, "%s: %v\n", cmdName, err)
		return nil, false
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		fmt.Fprintf(stderr, "%s: %v\n", cmdName, err)
		return nil, false
	}
	cfg, err := config.LoadSession(tmpPath)
	if err != nil {
		os.Remove(tmpPath)
		fmt.Fprintf(stderr, "%s: %s\n", cmdName, strings.ReplaceAll(err.Error(), tmpPath, cfgPath))
		return nil, false
	}
	if err := os.Rename(tmpPath, cfgPath); err != nil {
		os.Remove(tmpPath)
		fmt.Fprintf(stderr, "%s: %v\n", cmdName, err)
		return nil, false
	}
	stateDir := cfg.StateDir
	if stateDir == "" {
		stateDir, _ = config.StateDir()
	}
	if stateDir != "" && daemonUp(stateDir) != "" {
		fmt.Fprintf(stderr, "%s: note: a daemon is running with the previous config; run \"tack daemon stop\" so the next command starts with the updated config\n", cmdName)
	}
	return cfg, true
}

func isTopLevelMainLine(line string) bool {
	t := strings.TrimSpace(line)
	rest, ok := strings.CutPrefix(t, "main")
	if !ok {
		return false
	}
	return strings.HasPrefix(strings.TrimLeft(rest, " \t"), "=")
}

func hasTopLevelMain(b []byte) bool {
	for line := range strings.SplitSeq(string(b), "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") {
			return false
		}
		if isTopLevelMainLine(line) {
			return true
		}
	}
	return false
}

// setTopLevelMain sets or inserts top-level `main = "<name>"` before the first TOML table header.
func setTopLevelMain(existing []byte, name string) []byte {
	lineVal := fmt.Sprintf("main = %q", name)
	if len(bytes.TrimSpace(existing)) == 0 {
		return []byte(lineVal + "\n")
	}
	hadTrailingNL := bytes.HasSuffix(existing, []byte("\n"))
	raw := strings.TrimSuffix(string(existing), "\n")
	lines := strings.Split(raw, "\n")

	firstTable := len(lines)
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "[") {
			firstTable = i
			break
		}
	}
	for i := range firstTable {
		if isTopLevelMainLine(lines[i]) {
			lines[i] = lineVal
			out := strings.Join(lines, "\n")
			if hadTrailingNL {
				out += "\n"
			}
			return []byte(out)
		}
	}
	ins := 0
	for ins < firstTable && strings.HasPrefix(strings.TrimSpace(lines[ins]), "#") {
		ins++
	}
	insert := []string{lineVal}
	if ins == firstTable && firstTable < len(lines) {
		insert = append(insert, "")
	}
	lines = slices.Insert(lines, ins, insert...)
	out := strings.Join(lines, "\n")
	if hadTrailingNL {
		out += "\n"
	}
	return []byte(out)
}

// removeServerBlock removes the `[servers.<name>]` table from existing TOML bytes.
func removeServerBlock(existing []byte, name string) ([]byte, bool) {
	hadTrailingNL := bytes.HasSuffix(existing, []byte("\n"))
	raw := strings.TrimSuffix(string(existing), "\n")
	lines := strings.Split(raw, "\n")

	bracketDepth := 0
	start := -1
	end := len(lines)
	for i, l := range lines {
		t := strings.TrimSpace(stripTOMLComment(l))
		if bracketDepth == 0 && strings.HasPrefix(t, "[") {
			if start >= 0 {
				end = i
				break
			}
			if t == "[servers."+name+"]" || t == fmt.Sprintf("[servers.%q]", name) || t == "[servers.'"+name+"']" {
				start = i
				continue
			}
		}
		bracketDepth += tomlBracketDelta(t)
		if bracketDepth < 0 {
			bracketDepth = 0
		}
	}
	if start < 0 {
		return existing, false
	}
	if start > 0 && strings.TrimSpace(lines[start-1]) == "" {
		start--
	}
	kept := append(slices.Clone(lines[:start]), lines[end:]...)
	out := strings.Join(kept, "\n")
	if hadTrailingNL && out != "" {
		out += "\n"
	}
	return []byte(out), true
}

func stripTOMLComment(line string) string {
	inDouble, inSingle, esc := false, false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if esc {
			esc = false
			continue
		}
		if inDouble {
			if c == '\\' {
				esc = true
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}

func tomlBracketDelta(s string) int {
	inDouble, inSingle, esc, d := false, false, false, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if esc {
			esc = false
			continue
		}
		if inDouble {
			if c == '\\' {
				esc = true
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '[':
			d++
		case ']':
			d--
		}
	}
	return d
}

func validServerName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func printServers(cfg *config.Config, stdout io.Writer) int {
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tROLE\tKIND\tMODEL\tTARGET\tNOTES")
	for _, name := range slices.Sorted(maps.Keys(cfg.Servers)) {
		s := cfg.Servers[name]
		role := "—"
		if name == cfg.Main {
			role = "main"
		}
		model := s.Model
		if model == "" {
			model = "—"
		}
		target := serverTarget(s)
		notes := serverNotes(s)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", name, role, s.Kind, model, target, notes)
	}
	_ = tw.Flush()
	return exitOK
}

func serverTarget(s config.Server) string {
	switch s.Kind {
	case config.KindChild:
		if s.Ctx > 0 {
			return fmt.Sprintf("%s (ctx %d)", s.ModelPath, s.Ctx)
		}
		return s.ModelPath
	default:
		if s.Ctx > 0 {
			return fmt.Sprintf("%s (ctx %d)", s.URL, s.Ctx)
		}
		return s.URL
	}
}

func serverNotes(s config.Server) string {
	var parts []string
	if s.OnDemand {
		parts = append(parts, "on-demand")
	}
	if s.Fallback != "" {
		parts = append(parts, "fallback="+s.Fallback)
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, ", ")
}
