package loop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/tools"
)

// The done-verification rule (Config.VerifyDone; e1-calibration-preregistration-2026-10-18.md §4.2): after an edit or
// write succeeds, an edit task's done is refused until a verification has run since, at most VerifyRefusals times in a
// turn. A verification is a bash call whose parsed command line (perms.Engine.Analyze) runs go build, go vet or go
// test, one of a short list of other toolchains' builds and tests (otherVerification) outside a Go workspace, or one of
// the workspace's own verification commands (Config.VerifyCommands); it need not pass.

// VerifyRefusals is how many times a turn refuses done for want of a verification; the next done ends the turn.
const VerifyRefusals = 3

// verifyTailLines is how many lines of a verification's output a refusal quotes.
const verifyTailLines = 20

// What done answers when it ends the turn with Config.VerifyDone on and the last change unverified, or verified by a
// build or test that failed, or by a test run that ran nothing; otherwise it answers "done". A run that ran nothing is
// reported and not refused (DESIGN §6.3). The calibration's records read them (pilot.TackSummary).
// VerifyRefusal begins every refusal of done for want of a verification.
const VerifyRefusal = "done refused: no build or test has run since"

// VerifyAdvice ends every refusal: the cheapest verification that counts. A whole-repository go test can fail for
// reasons the change cannot fix (ken's, on the sandbox's loopback refusal), so it is not what the refusal asks for.
const VerifyAdvice = "Run go build ./..., or go test on the package you changed, then call done."

const (
	DoneUnverified   = "done (unverified: no build or test ran after the last change)"
	DoneVerifyFailed = "done (the last build or test after the last change failed)"
	DoneNoTests      = "done (the last test run after the last change ran no tests)"
)

// verification is one bash call that ran go build, go vet or go test: the turn's call number, its command line, its
// exit status (-1 when it was stopped), the last lines of its output, and whether all it did was a go test that ran
// nothing.
type verification struct {
	call    int
	command string
	exit    int
	tail    string
	nothing bool
}

// verifyState is a turn's record for the rule: the call number of its latest successful non-documentation edit or write
// (0 for none), its latest verification, how many times done has been refused, what the turn did to the tests, and what
// counts as a verification in the workspace this turn.
type verifyState struct {
	change     int
	changePath string
	fixChange  int
	last       *verification
	refusals   int
	tests      testChanges
	counted    verifiers
	fix        string        // Config.FixTest
	fixRun     *verification // the latest call that ran fix
}

var exitStatusRe = regexp.MustCompile(`\[exit status (\d+)\]\n?$`)

// observe records a call the tool ran: call is its number in the turn, ran what the tool returned.
func (v *verifyState) observe(call int, name string, input json.RawMessage, ran tools.Result, eng *perms.Engine) {
	switch name {
	case "edit", "write":
		if !ran.IsError {
			v.fixChange = call
			var in struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(input, &in) != nil || !isDocPath(in.Path) {
				v.change = call
				v.changePath = in.Path
			}
		}
	case "bash":
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(input, &in) != nil {
			return
		}
		v.tests.commands(eng, in.Command, ran)
		if v.fix != "" && RunsTest(eng, v.fix, in.Command) {
			v.fixRun = ranAs(call, in.Command, ran)
		}
		if !v.counted.counts(eng, in.Command) {
			return
		}
		v.last = ranAs(call, in.Command, ran)
		v.last.nothing = readableGoTest(eng, v.counted, in.Command) && ranNothing(ran.Text)
	}
}

// ranAs is the record of call, a bash call running command that returned ran: its exit status (-1 when it was stopped)
// and the last verifyTailLines lines of its output.
func ranAs(call int, command string, ran tools.Result) *verification {
	exit := 0
	if ran.IsError {
		exit = -1
		if m := exitStatusRe.FindStringSubmatch(ran.Text); m != nil {
			exit, _ = strconv.Atoi(m[1])
		}
	}
	lines := strings.Split(strings.TrimRight(ran.Text, "\n"), "\n")
	if len(lines) > verifyTailLines {
		lines = lines[len(lines)-verifyTailLines:]
	}
	return &verification{call: call, command: command, exit: exit, tail: strings.Join(lines, "\n")}
}

// verified reports whether a verification has run since the latest change (true when nothing has changed).
func (v *verifyState) verified() bool {
	return v.change == 0 || v.last != nil && v.last.call > v.change
}

// refusal is done's answer when the latest change is unverified: the call that made it, the latest verification before
// it, if any, and what to do.
func (v *verifyState) refusal() string {
	if v.fix != "" {
		return v.fixRefusal()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s your change at call %d.", VerifyRefusal, v.change)
	if l := v.last; l != nil {
		status := fmt.Sprintf("exited %d", l.exit)
		if l.exit < 0 {
			status = "was stopped"
		}
		fmt.Fprintf(&b, " The last one, `%s` at call %d, %s:\n%s\n", l.command, l.call, status, l.tail)
	} else {
		b.WriteString(" ")
	}
	for _, l := range v.counted.unusable {
		fmt.Fprintf(&b, "The declared verification command %s names no program tack finds here, so it cannot count.\n", l)
	}
	if v.counted.first != "" {
		fmt.Fprintf(&b, "Run %s, this workspace's verification command, then call done.", v.counted.first)
	} else {
		b.WriteString(workspaceAdvice(v.counted.root, v.changePath))
	}
	return b.String()
}

// finish is done's answer when it ends the turn.
func (v *verifyState) finish() string {
	switch {
	case !v.verified():
		return DoneUnverified
	case v.change > 0 && v.last.exit != 0:
		return DoneVerifyFailed
	case v.change > 0 && v.last.nothing:
		return DoneNoTests
	}
	return "done"
}

// verifiers is what counts as a verification in a workspace: its declared verification commands (Config.VerifyCommands)
// as resolved once (resolveVerifiers), and its workspace root for refusal advice.
type verifiers struct {
	declared []perms.Simple // the declared lines' simple commands that run a program, every argument literal
	first    string         // the first declared line that has one: what a refusal of done asks for; "" for none
	unusable []string       // the declared lines that have none, which can never count
	root     string
}

// resolveVerifiers resolves lines, the declared verification commands, as eng parses them in its workspace. A builtin in a
// line (the cd in "cd web && make check") is where the program runs, not what verifies, and is left out; a line left
// with nothing (a program not found, an argument that expands at run time) is unusable.
func resolveVerifiers(eng *perms.Engine, lines []string) verifiers {
	v := verifiers{}
	if eng != nil {
		v.root = eng.Root
	}
	for _, line := range lines {
		n := len(v.declared)
		for _, s := range eng.Analyze(line) {
			if s.Program != "" && wellFormed(s) && !slices.Contains(s.Literal, false) {
				v.declared = append(v.declared, s)
			}
		}
		switch {
		case len(v.declared) == n:
			v.unusable = append(v.unusable, line)
		case v.first == "":
			v.first = line
		}
	}
	return v
}

// IsVerification reports whether command, as eng parses it, runs a verification in one of its simple commands: go build,
// go vet or go test; another toolchain's build or test (otherVerification); or one of declared, the workspace's own
// verification command lines (declaredVerification), resolved now. Text that only names them (echo go test) does not;
// without an engine nothing does.
func IsVerification(eng *perms.Engine, declared []string, command string) bool {
	if eng == nil {
		return false
	}
	return resolveVerifiers(eng, declared).counts(eng, command)
}

// counts reports whether command, as eng parses it, runs one of v's verifications in one of its simple commands. Without an
// engine nothing does.
func (v verifiers) counts(eng *perms.Engine, command string) bool {
	if eng == nil {
		return false
	}
	for _, s := range eng.Analyze(command) {
		if isGoVerification(s) || otherVerification(s) || declaredVerification(s, v.declared) {
			return true
		}
	}
	return false
}

// isGoVerification reports whether s runs go build, go vet or go test.
func isGoVerification(s perms.Simple) bool {
	sub, _ := goSubcommand(s)
	return sub == "build" || sub == "vet" || sub == "test"
}

// declaredVerification reports whether s runs one of ds: the same program, resolved, with ds's arguments first and in
// order. Any arguments after them are allowed, so a declared bare program (make) counts with any arguments (make clean),
// and a declared make check counts make check -n, while make -j4 check does not.
func declaredVerification(s perms.Simple, ds []perms.Simple) bool {
	if !wellFormed(s) {
		return false
	}
	for _, d := range ds {
		if s.Program != d.Program || len(s.Args) < len(d.Args) {
			continue
		}
		if slices.Equal(s.Args[:len(d.Args)], d.Args) && !slices.Contains(s.Literal[:len(d.Args)], false) {
			return true
		}
	}
	return false
}

// wellFormed reports whether s has a Literal entry for each argument, as perms.Engine.Analyze makes it. One that does not
// is never read, rather than indexed out of range.
func wellFormed(s perms.Simple) bool { return len(s.Literal) == len(s.Args) }

// isDocPath reports whether p is a pure documentation file (.md, .rst, .adoc, or a .txt file that is not a build or
// dependency manifest) whose edits require no code build to finish.
func isDocPath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(p))
	switch strings.ToLower(filepath.Ext(base)) {
	case ".md", ".rst", ".adoc":
		return true
	case ".txt":
		if base == "cmakelists.txt" || strings.HasPrefix(base, "requirements") || strings.HasPrefix(base, "constraints") {
			return false
		}
		return true
	}
	return false
}

// workspaceAdvice returns the verification guidance for root when no custom [[verify]] command is declared.
func workspaceAdvice(root, changePath string) string {
	if root == "" {
		return VerifyAdvice
	}
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(root, name))
		return err == nil
	}
	const (
		rustAdvice    = "Run cargo test or cargo build, then call done."
		pyAdvice      = "Run pytest, then call done."
		nodeAdvice    = "Run npm test, then call done."
		swiftAdvice   = "Run swift test or swift build, then call done."
		unknownAdvice = "Run this workspace's build or test command, or call done again if it has none."
	)
	hasGo := has("go.mod")
	hasRust := has("Cargo.toml")
	hasPy := has("pyproject.toml") || has("pytest.ini") || has("setup.py")
	hasNode := has("package.json")
	hasSwift := has("Package.swift")
	switch strings.ToLower(filepath.Ext(changePath)) {
	case ".go":
		if hasGo || (!hasRust && !hasPy && !hasNode && !hasSwift) {
			return VerifyAdvice
		}
	case ".rs":
		if hasRust {
			return rustAdvice
		}
	case ".py":
		if hasPy {
			return pyAdvice
		}
	case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs":
		if hasNode {
			return nodeAdvice
		}
	case ".swift":
		if hasSwift {
			return swiftAdvice
		}
	}
	switch {
	case hasGo:
		return VerifyAdvice
	case hasRust:
		return rustAdvice
	case hasPy:
		return pyAdvice
	case hasNode:
		return nodeAdvice
	case hasSwift:
		return swiftAdvice
	}
	return unknownAdvice
}

// pythonName matches a Python interpreter's name: python, python3, python3.12.
var pythonName = regexp.MustCompile(`^python(\d+(\.\d+)?)?$`)

// otherVerification reports whether s runs one of the built-in builds or tests beside Go's: pytest (directly, via
// python -m pytest, uv run pytest or poetry run pytest), npm/pnpm/yarn/bun test and run test|build|check|typecheck,
// cargo build|test|check, swift build|test, and make test|check|build. Only arguments up to the first run-time
// expansion are read, and unknown valued flags err toward not counting.
func otherVerification(s perms.Simple) bool {
	if s.Program == "" || !wellFormed(s) {
		return false
	}
	args := s.Args
	if i := slices.Index(s.Literal, false); i >= 0 {
		args = args[:i]
	}
	switch name := filepath.Base(s.Name); {
	case name == "pytest" || name == "py.test":
		return true
	case pythonName.MatchString(name):
		return runsPythonPytest(args)
	case name == "uv":
		pos := positionals(args, "--directory", "--project", "--python", "-p")
		return len(pos) > 1 && pos[0] == "run" && runsWrappedPytest(pos[1:])
	case name == "poetry":
		pos := positionals(args, "-C", "--directory")
		return len(pos) > 1 && pos[0] == "run" && runsWrappedPytest(pos[1:])
	case name == "npm" || name == "pnpm" || name == "yarn" || name == "bun":
		pos := positionals(args, "--prefix", "-C", "--dir", "--filter", "--cwd")
		if len(pos) == 0 {
			return false
		}
		if pos[0] == "test" || (name == "npm" && pos[0] == "t") {
			return true
		}
		if (name == "pnpm" || name == "yarn" || name == "bun") && isJSVerifyScript(pos[0]) {
			return true
		}
		return len(pos) > 1 && (pos[0] == "run" || (name == "npm" || name == "pnpm") && pos[0] == "run-script") &&
			isJSVerifyScript(pos[1])
	case name == "cargo":
		pos := positionals(args, "-C", "--config", "-Z", "--manifest-path", "--target", "--package", "-p")
		if len(pos) > 0 && strings.HasPrefix(pos[0], "+") {
			pos = pos[1:]
		}
		return len(pos) > 0 && (pos[0] == "build" || pos[0] == "test" || pos[0] == "check")
	case name == "swift":
		pos := positionals(args, "--package-path", "--scratch-path", "-c", "--configuration")
		return len(pos) > 0 && (pos[0] == "test" || pos[0] == "build")
	case name == "make" || name == "gmake":
		targets := positionals(args, "-C", "-f", "-I", "-o", "-W", "--directory", "--file", "--makefile")
		return slices.Contains(targets, "test") || slices.Contains(targets, "check") || slices.Contains(targets, "build")
	}
	return false
}

func runsPythonPytest(args []string) bool {
	for i, a := range args {
		if a == "-m" {
			return i+1 < len(args) && args[i+1] == "pytest"
		}
		if !strings.HasPrefix(a, "-") {
			return false
		}
	}
	return false
}

func runsWrappedPytest(pos []string) bool {
	if len(pos) == 0 {
		return false
	}
	base := filepath.Base(pos[0])
	if base == "pytest" || base == "py.test" {
		return true
	}
	return pythonName.MatchString(base) && runsPythonPytest(pos[1:])
}

func isJSVerifyScript(script string) bool {
	return script == "test" || script == "build" || script == "check" || script == "typecheck"
}

// positionals is args without its flags: an argument starting with - is a flag, and one of valued, written apart from its
// value, takes the next argument with it.
func positionals(args []string, valued ...string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case slices.Contains(valued, a):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			out = append(out, a)
		}
	}
	return out
}

// goSubcommand is the go subcommand s runs and the arguments after it, "" when s is not go or the subcommand expands at
// run time.
func goSubcommand(s perms.Simple) (string, []string) {
	if filepath.Base(s.Program) != "go" {
		return "", nil
	}
	args, lit := s.Args, s.Literal
	if len(args) >= 2 && args[0] == "-C" { // go -C dir test
		args, lit = args[2:], lit[2:]
	}
	if len(args) == 0 || !lit[0] {
		return "", nil
	}
	return args[0], args[1:]
}

// readableGoTest reports whether command's output can say go test ran nothing: any other verification beside it (a go
// build or vet, another toolchain's, a declared one) verified something whatever the test run did, and a pipe may have
// taken away the lines that said a test ran.
func readableGoTest(eng *perms.Engine, v verifiers, command string) bool {
	if perms.HasPipe(command) {
		return false
	}
	for _, s := range eng.Analyze(command) {
		if sub, _ := goSubcommand(s); sub == "build" || sub == "vet" {
			return false
		}
		if sub, _ := goSubcommand(s); sub != "test" && (otherVerification(s) || declaredVerification(s, v.declared)) {
			return false
		}
	}
	return true
}

// The fix task's done check (Config.FixTest): after a change, done is refused until the named test has run since, at
// most VerifyRefusals times in a turn (counted with the done-verification rule's refusals); done then says whether
// it passed. Other verifications do not count for it.

// FixRefusal begins every refusal of done for want of a run of the named test.
const FixRefusal = "done refused: the test this task fixes has not run since"

// What done answers in a fix task when it ends the turn: whether the named test's latest run since the last change
// passed, or that none ran.
const (
	DoneFixPassed = "done (the named test passed after the last change)"
	DoneFixFailed = "done (the named test failed after the last change)"
	DoneFixNotRun = "done (the named test has not run since the last change)"
)

// refuses reports whether done is refused now: in a fix task, for want of a run of the named test since the change;
// otherwise, with the done-verification rule on (verifyDone), for want of a verification. Neither refuses more than
// VerifyRefusals times.
func (v *verifyState) refuses(verifyDone bool) bool {
	switch {
	case v.refusals >= VerifyRefusals:
		return false
	case v.fix != "":
		return !v.fixVerified()
	}
	return verifyDone && !v.verified()
}

func (v *verifyState) latestFixChange() int {
	return max(v.fixChange, v.change)
}

// fixVerified reports whether the named test has run since the latest change (true when nothing has changed).
func (v *verifyState) fixVerified() bool {
	c := v.latestFixChange()
	return c == 0 || v.fixRun != nil && v.fixRun.call > c
}

// fixRefusal is done's answer in a fix task when the named test has not run since the change: the call that made it,
// the test's latest run before it, if any, and what to do.
func (v *verifyState) fixRefusal() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s your change at call %d.", FixRefusal, v.latestFixChange())
	if l := v.fixRun; l != nil {
		status := fmt.Sprintf("exited %d", l.exit)
		if l.exit < 0 {
			status = "was stopped"
		}
		fmt.Fprintf(&b, " Its last run, at call %d, %s:\n%s\n", l.call, status, l.tail)
	} else {
		b.WriteString(" ")
	}
	fmt.Fprintf(&b, "Run %s, as its own command, then call done.", v.fix)
	return b.String()
}

// fixFinish is done's answer in a fix task when it ends the turn.
func (v *verifyState) fixFinish() string {
	switch {
	case v.fixRun == nil || v.fixRun.call < v.latestFixChange():
		return DoneFixNotRun
	case v.fixRun.exit == 0:
		return DoneFixPassed
	}
	return DoneFixFailed
}

// RunsTest reports whether command, as eng parses it, runs the named test test, one simple command running a program
// with literal arguments (any other test is run by nothing), and nothing that could hide its exit status: no pipe,
// every simple command a cd or the test, and the test once. A call runs the test when it runs the same program,
// resolved, with the test's arguments in order, others allowed between them (go test -v -run TestX ./p runs go test
// -run TestX ./p) unless they change what runs (addsSelection). It does not follow a cd: the done check it serves is a
// report, and tack fix runs the test itself after the turn. Without an engine nothing does.
func RunsTest(eng *perms.Engine, test, command string) bool {
	if eng == nil || perms.HasPipe(command) {
		return false
	}
	want := eng.Analyze(test)
	if len(want) != 1 || want[0].Program == "" || !wellFormed(want[0]) || slices.Contains(want[0].Literal, false) {
		return false
	}
	ran := 0
	for _, s := range eng.Analyze(command) {
		switch {
		case s.Builtin == "cd":
		case s.Program == want[0].Program && hasInOrder(s, want[0].Args) && !addsSelection(filepath.Base(want[0].Name), s.Args, want[0].Args):
			ran++
		default:
			return false
		}
	}
	return ran == 1
}

// hasInOrder reports whether s's literal arguments hold args in order, not necessarily next to each other.
func hasInOrder(s perms.Simple, args []string) bool {
	if !wellFormed(s) {
		return false
	}
	i := 0
	for j, a := range s.Args {
		if i < len(args) && s.Literal[j] && a == args[i] {
			i++
		}
	}
	return i == len(args)
}

// Test-runner flags that change which tests run, or whether and how, by runner: go test's (-c compiles and runs nothing,
// -tags can bring back a file a build constraint dropped, -args passes the rest to the test binary), and pytest's,
// which select, change its settings or plugins (-o, -p, --noconftest, --confcutdir), or skip what ran before (--sw,
// --lf).
var (
	goSelection     = []string{"-run", "-skip", "-list", "-exec", "-c", "-tags", "-args"}
	pytestSelection = []string{"-k", "-m", "-o", "-p", "--override-ini", "--deselect", "--collect-only", "--co", "--lf",
		"--last-failed", "--noconftest", "--sw", "--stepwise", "--ignore", "--ignore-glob", "--confcutdir"}
)

// addsSelection reports whether a call's args, to the runner prog (the program's name), change what the named test's
// args select: a selection flag more often than the test has it (a second -run wins over the first), or go test's
// -count 0, which runs nothing. Each runner's own spellings count: go's -run=X and --run; pytest's attached short
// flags (-kEXPR, -pno:x) and its long options abbreviated, as argparse takes them (--desel). A runner other than go
// and pytest is read with both lists.
func addsSelection(prog string, args, test []string) bool {
	goList, pyList := prog != "pytest" && prog != "py.test" && !slices.Contains(test, "pytest"), prog != "go"
	count := func(as []string) map[string]int {
		m := map[string]int{}
		for _, a := range as {
			if name := selectionFlag(a, goSelection, false); goList && name != "" {
				m[name]++
			}
			if name := selectionFlag(a, pytestSelection, true); pyList && name != "" {
				m[name]++
			}
		}
		return m
	}
	had := count(test)
	for name, n := range count(args) {
		if n > had[name] {
			return true
		}
	}
	if goList {
		for i, a := range args {
			if a == "-count=0" || a == "--count=0" || (a == "-count" || a == "--count") && i+1 < len(args) && args[i+1] == "0" {
				return true
			}
		}
	}
	return false
}

// selectionFlag is the flag of list that a is, in any spelling its runner takes (pytest's with pytest), or "".
func selectionFlag(a string, list []string, pytest bool) string {
	name, _, _ := strings.Cut(a, "=")
	switch {
	case slices.Contains(list, name):
		return name
	case strings.HasPrefix(name, "--") && slices.Contains(list, name[1:]): // go's --run
		return name[1:]
	case pytest && len(name) > 2 && name[1] != '-' && slices.Contains(list, name[:2]): // pytest's -kEXPR
		return name[:2]
	case pytest && len(name) >= 4 && strings.HasPrefix(name, "--"): // an abbreviated long option
		for _, f := range list {
			if strings.HasPrefix(f, name) {
				return f
			}
		}
	}
	return ""
}
