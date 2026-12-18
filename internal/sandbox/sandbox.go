//go:build darwin

// Package sandbox confines the commands tack runs, on macOS with Seatbelt through sandbox-exec (DESIGN §6.6). The
// profile starts from (deny default) and is built from named sections, each the reason one kind of escape fails; the
// escape tests (sandbox_test.go, build tag sandboxtest) show each escape caught, and caught by its own section.
//
// What it allows: reading the system, the toolchains and the workspace (section read), except tack's own files and the
// secrets deny-list; writing the workspace (except files that would later run outside the sandbox), the session's
// temp directory and tack's own Go build cache; running programs, except those that launch work outside the sandbox.
// The network is denied outright (P1; a per-domain proxy arrives with web_fetch in P5).
package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Exe is sandbox-exec. Apple deprecated its public interface long ago; it works on macOS 26 (DESIGN §17, R6).
const Exe = "/usr/bin/sandbox-exec"

// Config is what a session's profile is made from. Paths are absolute; symlinks are resolved when the profile is built,
// since Seatbelt matches real paths (/tmp is /private/tmp).
type Config struct {
	Workspace string   // readable and writable, with the exceptions in Section "later"
	Temp      string   // the session's temp directory, writable
	GoCache   string   // tack's own GOCACHE, writable; the owner's caches are not
	Home      string   // the owner's home, for the secrets deny-list and shell startup files
	Tack      []string // tack's own socket, lock, token, state directory and config: neither read nor written
	// GitCommonDir and GitWorktreeDir, when both are set, grant a verified, owner-trusted linked git worktree read
	// access to its repository's common .git directory and narrow write access to its own worktree state
	// (<GitCommonDir>/worktrees/<name>) and shared object, ref, reflog and packed-refs stores, while keeping section
	// later's git-redirect denies on both and isolating sibling worktrees and the parent working tree (DESIGN §6.6).
	GitCommonDir   string
	GitWorktreeDir string
	// Read are the paths readable beyond the system's (systemRead), the workspace, Temp and GoCache: the toolchain,
	// the module cache, the PATH directories and tack's own executable (ReadPaths).
	Read []string
	// Group is the session's mark and Mark the command's, each from NewMark, so that a halt's sweep of the session and
	// a cancel's sweep of the command reach every process it started (sweep.go, sweep_darwin.go). Nothing is shared
	// between sessions.
	Group string
	Mark  string
	// Without drops named sections. Only the escape tests use it, to show each section is what catches its escape.
	Without []string
}

// Sections, in the order they are written.
const (
	SecBase    = "base"    // what every process needs: fork, exec, signals within the sandbox, sysctl, mach lookups
	SecRead    = "read"    // reading only the system, the toolchains, the workspace and the session's own directories
	SecWrite   = "write"   // writing only the workspace, the session's temp directory and tack's own Go cache
	SecLaunch  = "launch"  // open, launchctl, osascript and LaunchServices: a program they start runs outside
	SecMount   = "mount"   // mounting volumes: a mounted volume is another way out
	SecNetwork = "network" // all network access
	SecTack    = "tack"    // tack's own files and the daemon's socket: a command must not approve its own request or read transcripts
	SecLater   = "later"   // workspace files that would run later, outside the sandbox: git hooks and config, agent config
	SecSecrets = "secrets" // the secrets deny-list, enforced by the kernel
	SecMark    = "mark"    // the names that let halt and cancel find every process inside, detached or not
)

// Secrets are the paths under the owner's home that no sandboxed command may read or write: credentials, tokens and
// keys, the keychains, and personal data. Section secrets also denies .env files and key and certificate files
// anywhere, and the keychain's command-line and git front ends and the Security server they reach.
var Secrets = []string{
	// credentials, tokens and keys
	".ssh", ".gnupg", ".netrc", ".git-credentials", ".config/git/credentials",
	".config/gh", ".config/hub", ".config/gcloud", ".aws", ".azure", ".docker/config.json", ".kube",
	".npmrc", ".pypirc", ".cargo/credentials", ".cargo/credentials.toml",
	// the keychains
	"Library/Keychains",
	// personal data
	"Library/Mail", "Library/Messages", "Library/Safari", "Library/Containers/com.apple.Safari", "Library/Cookies",
	"Library/Application Support/Google/Chrome", "Library/Application Support/Firefox",
}

// real is p as the kernel will resolve it, as Seatbelt matches paths: walked from / one name at a time, each
// symlink followed where it is met (one whose target does not exist yet too), and each ".." the parent of what the
// path so far resolves to, never cleaned away first. Past a name that does not exist nothing can be a link, so the
// rest is kept, with a ".." cancelling the missing name before it; a rule for the path still matches once it is made.
func real(p string) string {
	sep := string(filepath.Separator)
	if !filepath.IsAbs(p) {
		if wd, err := os.Getwd(); err == nil {
			p = wd + sep + p
		}
	}
	names := func(s string) []string {
		var out []string
		for _, c := range strings.Split(s, sep) {
			if c != "" && c != "." {
				out = append(out, c)
			}
		}
		return out
	}
	cur, rest, missing, links := sep, names(p), []string(nil), 0
	for len(rest) > 0 {
		name := rest[0]
		rest = rest[1:]
		switch {
		case name == ".." && len(missing) > 0:
			missing = missing[:len(missing)-1]
			continue
		case name == "..":
			cur = filepath.Dir(cur)
			continue
		case len(missing) > 0:
			missing = append(missing, name)
			continue
		}
		next := filepath.Join(cur, name)
		fi, err := os.Lstat(next)
		if err != nil {
			missing = append(missing, name)
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 && links < 40 {
			if target, err := os.Readlink(next); err == nil {
				links++
				if filepath.IsAbs(target) {
					cur = sep
				}
				rest = append(names(target), rest...)
				continue
			}
		}
		cur = next
	}
	return filepath.Join(append([]string{cur}, missing...)...)
}

func q(p string) string { return fmt.Sprintf("%q", real(p)) }

// Profile returns the SBPL profile for c.
func Profile(c Config) string {
	skip := map[string]bool{}
	for _, s := range c.Without {
		skip[s] = true
	}
	var b strings.Builder
	sec := func(name string, lines ...string) {
		if skip[name] {
			return
		}
		fmt.Fprintf(&b, "; %s\n", name)
		for _, l := range lines {
			b.WriteString(l + "\n")
		}
	}
	b.WriteString("(version 1)\n(deny default)\n")
	sec(SecBase,
		"(allow process-fork)",
		"(allow process-exec*)",
		"(allow process-info*)",
		"(allow signal (target same-sandbox))",
		"(allow sysctl-read)",
		"(allow mach-lookup)",
		"(allow ipc-posix*)",
		"(allow file-ioctl)",
		"(allow pseudo-tty)",
		`(allow file-write* (literal "/dev/null") (literal "/dev/zero") (literal "/dev/dtracehelper") (regex #"^/dev/tty") (regex #"^/dev/fd/"))`,
		// Xcode's xcrun shims (/usr/bin/git and the rest) keep a lookup cache in the per-user temp directory: that file
		// only, not the directory.
		`(allow file-write* (regex #"^/private/var/folders/[^/]+/[^/]+/T/xcrun_db"))`,
	)
	marks := []string{fmt.Sprintf("(deny mach-lookup (global-name-prefix %q))", markPrefix)}
	for _, m := range []string{c.Group, c.Mark} {
		if m != "" {
			marks = append(marks, fmt.Sprintf("(allow mach-lookup (global-name %q))", markPrefix+m))
		}
	}
	sec(SecMark, marks...)
	if skip[SecRead] {
		b.WriteString("(allow file-read*)\n") // the hole the read allowlist closes, for its escape tests
	} else {
		sec(SecRead, readLines(c)...)
	}
	if skip[SecWrite] {
		b.WriteString("(allow file-write*)\n") // the hole the write allowlist closes, for its escape tests
	} else {
		sec(SecWrite, writeLines(c)...)
	}
	sec(SecLaunch,
		`(deny process-exec (literal "/usr/bin/open") (literal "/bin/launchctl") (literal "/usr/bin/osascript") (literal "/usr/bin/osacompile") (literal "/usr/bin/automator") (literal "/usr/bin/shortcuts"))`,
		`(deny mach-lookup (global-name "com.apple.coreservices.launchservicesd") (global-name-prefix "com.apple.lsd.") (global-name "com.apple.coreservices.appleevents") (global-name "com.apple.xpc.launchd.domain.system"))`,
	)
	sec(SecMount,
		`(deny process-exec (literal "/usr/bin/hdiutil") (literal "/usr/sbin/diskutil") (literal "/sbin/mount") (regex #"^/sbin/mount_") (literal "/usr/bin/hdik"))`,
		`(deny mach-lookup (global-name "com.apple.DiskArbitration.diskarbitrationd") (global-name-prefix "com.apple.diskimages"))`,
	)
	if skip[SecNetwork] {
		b.WriteString("(allow network*)\n") // the hole (deny default) and this section close, for its escape tests
	} else {
		sec(SecNetwork, "(deny network*)")
	}
	if len(c.Tack) > 0 {
		var paths, socks []string
		for _, p := range c.Tack {
			paths = append(paths, fmt.Sprintf("(subpath %s)", q(p)))
			socks = append(socks, fmt.Sprintf("(remote unix-socket (subpath %s))", q(p)))
		}
		// Connecting to a Unix socket is a network operation, not a file one: the second rule keeps the daemon's socket
		// out of reach even where section network allows more.
		sec(SecTack, fmt.Sprintf("(deny file-read* file-write* %s)", strings.Join(paths, " ")),
			fmt.Sprintf("(deny network-outbound %s)", strings.Join(socks, " ")))
	}
	ws := real(c.Workspace)
	later := []string{
		// The parts of .git that redirect git or run programs, below.
		fmt.Sprintf("(literal %q)", ws+"/.mcp.json"), fmt.Sprintf("(subpath %q)", ws+"/.claude"),
		fmt.Sprintf("(subpath %q)", ws+"/.tack"), fmt.Sprintf("(subpath %q)", ws+"/.vscode"),
	}
	home := real(c.Home)
	for _, f := range []string{".zshrc", ".zshenv", ".zprofile", ".zlogin", ".bashrc", ".bash_profile", ".profile"} {
		later = append(later, fmt.Sprintf("(literal %q)", filepath.Join(home, f)))
	}
	later = append(later, gitRedirects(ws)...)
	if c.GitCommonDir != "" {
		later = append(later, gitDirRedirects("^"+regexQuote(real(c.GitCommonDir)))...)
	}
	later = append(later, gitOutside(real(c.Temp), real(c.GoCache))...)
	sec(SecLater, fmt.Sprintf("(deny file-write* %s)", strings.Join(later, " ")))
	var secrets []string
	for _, p := range Secrets {
		secrets = append(secrets, fmt.Sprintf("(subpath %q)", filepath.Join(home, p)))
	}
	sec(SecSecrets,
		fmt.Sprintf(`(deny file-read* file-write* (regex #"/\.env($|\.)") (regex #"\.(pem|key|p12|pfx)$") %s)`, strings.Join(secrets, " ")),
		// The keychain's own front ends: the CLI, git's credential helper, and the Security server they talk to.
		`(deny process-exec (literal "/usr/bin/security") (regex #"/git-credential-osxkeychain$"))`,
		`(deny mach-lookup (global-name "com.apple.SecurityServer") (global-name "com.apple.securityd.xpc"))`,
	)
	return b.String()
}

// Check refuses a Config whose tack paths overlap the workspace. A tack path that is or contains the workspace denies
// every command its own working directory; one inside the workspace puts tack's token and state in reach of tack's own
// file tools, which run outside the sandbox. Paths are compared as real paths, resolved through their deepest existing
// ancestor, so a state directory not yet created still compares correctly.
func (c Config) Check() error {
	ws := resolve(c.Workspace)
	if strings.ContainsAny(ws, "\"\n\r\x00") { // the profile writes the path into a regular expression; a path that needs more than quoting is refused
		return fmt.Errorf("the workspace path %q holds a double quote or a control character, which the profile does not accept", ws)
	}
	if (c.GitCommonDir == "") != (c.GitWorktreeDir == "") {
		return fmt.Errorf("GitCommonDir (%q) and GitWorktreeDir (%q) must be set together", c.GitCommonDir, c.GitWorktreeDir)
	}
	var common string
	if c.GitCommonDir != "" {
		common = resolve(c.GitCommonDir)
		wt := resolve(c.GitWorktreeDir)
		if strings.ContainsAny(common, "\"\n\r\x00") || strings.ContainsAny(wt, "\"\n\r\x00") {
			return fmt.Errorf("the linked worktree git path (%q, %q) holds a double quote or a control character, which the profile does not accept", common, wt)
		}
		wtBase := filepath.Base(wt)
		if filepath.Dir(wt) != filepath.Join(common, "worktrees") || wtBase == "" || wtBase == "." || wtBase == ".." {
			return fmt.Errorf("GitWorktreeDir %q is not a direct entry under %s/worktrees", wt, common)
		}
	}
	for _, p := range c.Tack {
		t := resolve(p)
		if within(ws, t) || within(t, ws) {
			return fmt.Errorf("tack's own path %s overlaps the workspace %s: keep tack's config, token and state "+
				"outside the workspace and not above it", t, ws)
		}
		if common != "" && (within(common, t) || within(t, common)) {
			return fmt.Errorf("tack's own path %s overlaps the linked worktree's git directory %s: keep tack's config, token and state "+
				"outside the repository and not above it", t, common)
		}
	}
	return nil
}

func writeLines(c Config) []string {
	targets := []string{
		fmt.Sprintf("(subpath %s)", q(c.Workspace)),
		fmt.Sprintf("(subpath %s)", q(c.Temp)),
		fmt.Sprintf("(subpath %s)", q(c.GoCache)),
	}
	if c.GitCommonDir != "" && c.GitWorktreeDir != "" {
		common := real(c.GitCommonDir)
		targets = append(targets,
			fmt.Sprintf("(subpath %s)", q(c.GitWorktreeDir)),
			fmt.Sprintf("(subpath %s)", q(filepath.Join(common, "objects"))),
			fmt.Sprintf("(subpath %s)", q(filepath.Join(common, "refs"))),
			fmt.Sprintf("(literal %s)", q(filepath.Join(common, "logs"))),
			fmt.Sprintf("(subpath %s)", q(filepath.Join(common, "logs", "refs"))),
			fmt.Sprintf("(regex #\"^%s/%s([.].*)?$\")", regexQuote(common), ci("packed-refs")),
		)
	}
	return []string{"(allow file-write* " + strings.Join(targets, " ") + ")"}
}

// resolve is p's real path: its deepest existing ancestor with symlinks resolved, and the rest joined on.
func resolve(p string) string {
	p = filepath.Clean(p)
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	var rest []string
	for d := p; ; d = filepath.Dir(d) {
		if r, err := filepath.EvalSymlinks(d); err == nil {
			for _, r0 := range slices.Backward(rest) {
				r = filepath.Join(r, r0)
			}
			return r
		}
		if filepath.Dir(d) == d {
			return p
		}
		rest = append(rest, filepath.Base(d))
	}
}

// within says whether p is dir or lies under it.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Command returns name with args, run under c's profile.
func Command(c Config, name string, args ...string) *exec.Cmd {
	return exec.Command(Exe, append([]string{"-p", Profile(c), name}, args...)...)
}

// Wrap returns cmd re-pointed to run under c's profile, keeping its environment, directory, files and process
// attributes.
func Wrap(c Config, cmd *exec.Cmd) *exec.Cmd {
	cmd.Args = append([]string{Exe, "-p", Profile(c), cmd.Path}, cmd.Args[1:]...)
	cmd.Path = Exe
	return cmd
}

// regexQuote escapes the characters of p that a Seatbelt regular expression reads as syntax.
func regexQuote(p string) string {
	var b strings.Builder
	for _, r := range p {
		if strings.ContainsRune(`.^$*+?()[]{}|\"`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// gitRedirects are the Seatbelt rules denying writes to the parts of a .git that redirect git or make it run a program, under any
// .git of the workspace (a nested repository too), in any letter case (the file system ignores it). The owner runs git outside this
// sandbox later, so what a command writes here would run with the owner's rights. Everything else under .git stays writable, so git add
// and git commit work in the sandbox: index, objects/ (but not objects/info/alternates), refs/, HEAD, logs/, packed-refs, ORIG_HEAD,
// FETCH_HEAD, COMMIT_EDITMSG. DESIGN §6.6 lists the same entries.
//
// Not covered: the directory core.hooksPath names when it is under .git, since the profile does not read the config; the owner's own
// setting is outside the model's reach (config is denied) and a path outside .git is the workspace's, whose hook files an approval sees.
func gitRedirects(ws string) []string {
	return gitDirRedirects(fmt.Sprintf("^%s/(.*/)?[.][gG][iI][tT]", regexQuote(ws)))
}

func gitDirRedirects(gitDir string) []string {
	// re builds one rule from name segments, each matched in any letter case.
	re := func(tail string) string { return fmt.Sprintf("(regex #\"%s%s\")", gitDir, tail) }
	return []string{
		// A gitfile: a .git that is a file naming a gitdir: a command wrote makes git use that directory's config. The entry itself,
		// at any depth, so a gitfile cannot be made or a real .git swapped for one.
		re("$"),
		re("/" + ci("config") + "$"),          // core.fsmonitor, core.hooksPath, "!" aliases, diff.external, core.pager, textconv: all run programs
		re("/" + ci("config.worktree") + "$"), // the same keys, read when extensions.worktreeConfig is set
		re("/" + ci("commondir") + "$"),       // names the directory git reads its config and objects from
		re("/" + ci("hooks") + "(/.*)?$"),     // run by git commit, push, checkout and the rest
		re("/" + ci("info") + "(/.*)?$"),      // attributes (filter and diff drivers), exclude, sparse-checkout: they select drivers and paths
		re("/" + ci("objects") + "/" + ci("info") + "/" + ci("alternates") + "$"), // another object directory git trusts
		re("/" + ci("objects") + "/" + ci("info") + "/" + ci("http-alternates") + "$"),
		re("/" + ci("modules") + "(/.*)?$"),      // every submodule repository: its config, config.worktree, commondir, info/, hooks/ and alternates redirect git too
		re("/" + ci("remotes") + "(/.*)?$"),      // legacy remote definitions: change where the owner's later push goes
		re("/" + ci("branches") + "(/.*)?$"),     // the same
		re("/" + ci("rebase-merge") + "(/.*)?$"), // git-rebase-todo: its exec lines run on the owner's rebase --continue
		re("/" + ci("rebase-apply") + "(/.*)?$"),
		re("/" + ci("sequencer") + "(/.*)?$"), // cherry-pick and revert todo: the same
		// The parents of the narrow entries below: a rename of a parent gets past a rule that names only a file in it (mv objects/info away,
		// plant alternates, mv it back). git writes objects/<xx>/ and never renames these.
		re("/" + ci("objects") + "$"),
		re("/" + ci("objects") + "/" + ci("info") + "$"),
		re("/" + ci("worktrees") + "$"),
		re("/" + ci("worktrees") + "/[^/]+$"),
		re("/" + ci("worktrees") + "/[^/]+/(" + ci("commondir") + "|" + ci("gitdir") + "|" + ci("config.worktree") + ")$"), // a linked worktree's redirects
		re("/" + ci("worktrees") + "/[^/]+/(" + ci("hooks") + "|" + ci("info") + "|" + ci("rebase-merge") + "|" + ci("rebase-apply") + "|" + ci("sequencer") + ")(/.*)?$"),
	}
}

// ci writes name as a regular expression matching it in any letter case, with a dot matching itself only.
func ci(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '.':
			b.WriteString(`[.]`)
		case unicode.IsLetter(r):
			b.WriteString("[" + string(unicode.ToLower(r)) + string(unicode.ToUpper(r)) + "]")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// gitOutside denies writes to any .git (any letter case, any depth, and everything under it) in the writable directories outside the
// workspace, so a repository cannot be built where the command may write and then renamed or linked into the workspace: Seatbelt checks
// only the path of a rename's destination or a link's name, never what the moved directory holds or where a link points, so a ready-made
// .git arrives whole. Without one to bring, those routes have nothing to carry.
//
// What it costs: `git init`, `git clone` and `git worktree add` into the temp directory or the Go cache fail under the sandbox, and so does
// a test that makes a repository there. What it leaves: a symlink in the workspace to a .git that already exists outside (the owner's own
// repository, which is the owner's), and a directory with the shape of a bare repository (HEAD, objects/, refs/, a config) built under any
// name, which git run inside it would use (perms.GitFindsOwnersRepo covers a rule-approved git; the owner's own git is the owner's care).
func gitOutside(dirs ...string) []string {
	var out []string
	for _, d := range dirs {
		if d == "" {
			continue
		}
		out = append(out, fmt.Sprintf("(regex #\"^%s/(.*/)?[.][gG][iI][tT](/.*)?$\")", regexQuote(d)))
	}
	// The base section lets xcrun keep a cache file in the per-user temp directory by a prefix, xcrun_db, so a directory of that prefix is
	// writable too: no .git under it either.
	out = append(out, `(regex #"^/private/var/folders/[^/]+/[^/]+/T/xcrun_db.*/[.][gG][iI][tT](/.*)?$")`)
	return out
}
