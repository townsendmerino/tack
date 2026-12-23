package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/trust"
	"github.com/townsendmerino/tack/internal/window"
)

func trustUsage(w io.Writer) {
	fmt.Fprint(w, `usage: tack trust [-yes DIGEST] [-config FILE] [path]

Show a repository's .tack/config.toml (or repository root state when absent) and its digest;
with -yes DIGEST, record the owner's trust grant in tack's state directory.

Flags:
  -config FILE    config file (default ~/.config/tack/config.toml)
  -yes DIGEST     trust the configuration whose digest starts with DIGEST ("none" when no .tack/config.toml exists)
`)
}

// trustCmd is `tack trust [-yes DIGEST] [-config FILE] [path]` (DESIGN §6.6): the owner's trust in a repository's own
// configuration, .tack/config.toml (or in the repository root itself when absent, authorizing linked git worktrees in
// the sandbox). Without -yes it shows the file, escaped, and what trusting it would mean; with -yes it records the
// grant for exactly that content. A change to the file afterwards untrusts it. The grant is written to the state
// directory, which the sandbox denies to commands, so only the owner outside the sandbox can make one.
func trustCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("trust", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {}
	cfgPath := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	yes := fl.String("yes", "", "trust the configuration whose digest starts with this, as shown; without it, show the file")
	if err := fl.Parse(permuteServerFlags(fl, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			trustUsage(stdout)
			return exitOK
		}
		trustUsage(stderr)
		return exitUsage
	}
	if fl.NArg() > 1 {
		fmt.Fprintf(stderr, "tack trust: unexpected argument %q\n", fl.Arg(1))
		trustUsage(stderr)
		return exitUsage
	}
	fail := func(err any) int {
		fmt.Fprintln(stderr, "tack trust:", err)
		return exitError
	}
	yesGiven, cfgGiven := false, false
	fl.Visit(func(f *flag.Flag) {
		yesGiven = yesGiven || f.Name == "yes"
		cfgGiven = cfgGiven || f.Name == "config"
	})
	if yesGiven {
		// A grant is the owner's act. It needs a person at a terminal, and it is refused inside a sandbox, where the one
		// asking could be a command a model ran.
		if inSandboxNow() {
			return fail("-yes is refused inside a sandbox: run tack trust from your own terminal, outside tack's sandbox")
		}
		if !stdinIsTerminal() {
			return fail("-yes needs a terminal on stdin: trusting a repository is for you to do, not a script or a command")
		}
	}
	path := "."
	if fl.NArg() == 1 {
		path = fl.Arg(0)
	}
	root, err := trust.Canonical(path)
	if err != nil {
		return fail(err)
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return fail(path + " is not a directory")
	}
	repo, digest, err := trust.ReadRepo(root)
	if err == nil {
		err = trust.CheckRepo(repo)
	}
	if err == nil {
		err = perms.CheckExtraEnv(repo.Commands.Env)
	}
	if err != nil {
		return fail(err.Error() + "; nothing was trusted")
	}
	stateDir, err := usageStateDir(*cfgPath)
	if err != nil {
		return fail(err)
	}
	cfgArg := ""
	if cfgGiven && *cfgPath != "" {
		cfgArg = " -config " + *cfgPath
	}
	if digest == "" {
		fmt.Fprintf(stdout, "%s has no %s. Trusting this repository root authorizes its linked git worktrees in the sandbox while pinning the absence of %s; a file added later is not trusted until you run tack trust again.\n",
			root, trust.ConfigPath, trust.ConfigPath)
	} else {
		text, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(trust.ConfigPath)))
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "%s/%s, as it is now (invisible characters shown escaped):\n\n%s\n", root, trust.ConfigPath, window.EscapeInvisible(string(text)))
		fmt.Fprintln(stdout, describeRepoTrust(repo))
	}
	if !yesGiven {
		fmt.Fprintf(stdout, "tack trust -yes %s%s %s trusts this exact state; a change to %s, by anyone, untrusts it.\n",
			shortDigest(digest), cfgArg, path, trust.ConfigPath)
		return exitOK
	}
	// The digest the owner read is the one trusted: a file that changed since it was shown is a different file.
	given := strings.ToLower(strings.TrimSpace(*yes))
	matches := digest == "" && given == "none" || digest != "" && strings.HasPrefix(digest, given)
	switch {
	case digest != "" && len(given) < minDigest:
		return fail(fmt.Sprintf("the digest is too short: give at least %d characters of the one shown", minDigest))
	case !matches:
		return fail(fmt.Sprintf("the digest %q is not the file that was shown: its digest is now %s; run tack trust%s %s to read it again", *yes, shortDigest(digest), cfgArg, path))
	}
	if err := trust.Open(stateDir).Trust(root, digest, time.Now()); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "trusted %s (config %s)\n", root, shortDigest(digest))
	return exitOK
}

func describeRepoTrust(repo trust.Repo) string {
	hasEnv := len(repo.Commands.Env) > 0
	hasMode := repo.Session.MaxMode != ""
	switch {
	case hasEnv && hasMode:
		return fmt.Sprintf("Trusting it lets this repository's commands see the environment variables %v (in addition to the usual short list) and caps sessions in this repository at mode %q.",
			repo.Commands.Env, repo.Session.MaxMode)
	case hasEnv:
		return fmt.Sprintf("Trusting it lets this repository's commands see the environment variables %v, in addition to the usual short list.",
			repo.Commands.Env)
	case hasMode:
		return fmt.Sprintf("Trusting it caps sessions in this repository at mode %q (no extra environment variables are granted).",
			repo.Session.MaxMode)
	default:
		return "Trusting it grants no extra environment variables and sets no session mode ceiling (and authorizes linked git worktrees of this repository in the sandbox)."
	}
}

func shortDigest(d string) string {
	if d == "" {
		return "none"
	}
	return d[:minDigest]
}

// stdinIsTerminal and inSandboxNow are who is asking, as -yes checks it; tests replace them.
var (
	stdinIsTerminal = func() bool { return isatty.IsTerminal(os.Stdin.Fd()) }
	inSandboxNow    = inSandbox
)

// minDigest is the fewest characters of the digest -yes takes, and the number tack trust shows: 16 hex characters are 64
// bits, enough that a file crafted to share its prefix with the one shown is out of reach of brute force (32 bits is
// minutes on a GPU).
const minDigest = 16
