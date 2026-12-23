package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
)

const sessionsUsageLine = "tack sessions list|show|attach|fork|export [-config FILE] [flags] [args]"

// sessionsCmd is `tack sessions list|show|attach|fork|export` (DESIGN §10).
func sessionsCmd(args []string, stdout, stderr io.Writer) int {
	sub, subArgs, code, done := splitGroupArgs("tack sessions", sessionsUsageLine, args, stdout, stderr)
	if done {
		return code
	}
	switch sub {
	case "list":
		return sessionsListCmd(subArgs, stdout, stderr)
	case "show":
		return sessionsShowCmd(subArgs, stdout, stderr)
	case "attach":
		return sessionsAttachCmd(subArgs, stdout, stderr)
	case "fork":
		return sessionsForkCmd(subArgs, stdout, stderr)
	case "export":
		return sessionsExportCmd(subArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tack sessions: unknown command %q; want list, show, attach, fork or export\n", sub)
		return exitUsage
	}
}

func sessionsListCmd(args []string, stdout, stderr io.Writer) int {
	const listUsage = "tack sessions list [-here | -workspace DIR | -all] [-config FILE]"
	fs := flag.NewFlagSet("sessions list", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	wsFlag := fs.String("workspace", "", "filter to sessions in this workspace")
	hereFlag := fs.Bool("here", false, "filter to sessions in the current directory's workspace")
	allFlag := fs.Bool("all", false, "list sessions across all workspaces (the default)")
	if code, ok := parseFlags(fs, args, argSpec{cmd: "tack sessions list", usage: listUsage, minArgs: 0, maxArgs: 0}, stdout, stderr); !ok {
		return code
	}
	if *hereFlag && *wsFlag != "" {
		fmt.Fprintln(stderr, "tack sessions list: -here and -workspace exclude each other")
		return exitUsage
	}
	if *allFlag && (*hereFlag || *wsFlag != "") {
		fmt.Fprintln(stderr, "tack sessions list: -all cannot be combined with -here or -workspace")
		return exitUsage
	}
	ws := *wsFlag
	if *hereFlag {
		ws = gitRoot()
	} else if ws != "" {
		abs, err := filepath.Abs(ws)
		if err != nil {
			fmt.Fprintln(stderr, "tack sessions list:", err)
			return exitError
		}
		ws = abs
	}
	stateDir, err := usageStateDir(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions list:", err)
		return exitError
	}
	sessions, err := listSessionsAny(stateDir, ws)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions list:", err)
		return exitError
	}
	if len(sessions) == 0 {
		fmt.Fprintln(stdout, "no sessions")
		return exitOK
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tMODE\tCREATED\tWORKSPACE\tTITLE")
	for _, s := range sessions {
		status := s.Status
		if s.Pending > 0 {
			status += fmt.Sprintf(" (%d waiting)", s.Pending)
		}
		title := s.Title
		if title == "" {
			title = "—"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			s.ID, status, s.Mode, s.Created.Local().Format("2006-01-02 15:04"), homePath(s.Workspace), title)
	}
	_ = tw.Flush()
	return exitOK
}

// listSessionsAny asks a running daemon (without starting one), falling back to reading the store directly.
func listSessionsAny(stateDir, ws string) ([]proto.SessionInfo, error) {
	if c, err := daemon.Dial(stateDir, cliClient, nil, 0); err == nil {
		defer c.Close()
		var res proto.SessionListResult
		if err := c.Call(proto.MethodSessionList, proto.SessionListParams{Workspace: ws}, &res); err == nil {
			return res.Sessions, nil
		}
	}
	st, err := store.Open(stateDir)
	if err != nil {
		return nil, err
	}
	ids, err := st.Sessions()
	if err != nil {
		return nil, err
	}
	wantWS := ""
	if ws != "" {
		wantWS = evalOrClean(ws)
	}
	var out []proto.SessionInfo
	for _, id := range ids {
		info, ok := readSessionInfo(st, id)
		if !ok {
			continue
		}
		if wantWS != "" && evalOrClean(info.Workspace) != wantWS {
			continue
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b proto.SessionInfo) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(b.ID, a.ID))
	})
	return out, nil
}

func evalOrClean(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// readSessionInfo builds SessionInfo from id's event log directly when no daemon is running.
func readSessionInfo(st *store.Store, id proto.SessionID) (proto.SessionInfo, bool) {
	evs, err := st.Events(id, 0)
	if err != nil || len(evs) == 0 {
		return proto.SessionInfo{}, false
	}
	var info proto.SessionInfo
	info.ID = id
	var created, turnOpen, held bool
	for _, ev := range evs {
		switch ev.Type {
		case proto.EvSessionCreated:
			v, err := ev.Decode()
			if err != nil {
				return proto.SessionInfo{}, false
			}
			sc := v.(proto.SessionCreated)
			created = true
			info.Workspace, info.Created, info.Model, info.Mode, info.Parent = sc.Workspace, ev.Time, sc.Model, sc.Mode, sc.Parent
		case proto.EvModeChanged:
			v, err := ev.Decode()
			if err != nil {
				return proto.SessionInfo{}, false
			}
			info.Mode = v.(proto.ModeChanged).Mode
		case proto.EvUserMessage:
			if info.LastTurnAt == nil {
				if v, err := ev.Decode(); err == nil {
					info.Title = sessionPromptTitle(v.(proto.UserMessage))
				}
			}
			t := ev.Time
			info.LastTurnAt = &t
			turnOpen = true
		case proto.EvTurnEnd:
			turnOpen = false
		case proto.EvSessionHeld:
			held = true
		case proto.EvSessionReleased:
			held = false
		}
	}
	if !created {
		return proto.SessionInfo{}, false
	}
	switch {
	case held:
		info.Status = proto.StatusHeld
	case turnOpen:
		info.Status = proto.StatusInterrupted
	default:
		info.Status = proto.StatusIdle
	}
	return info, true
}

func sessionPromptTitle(m proto.UserMessage) string {
	for _, b := range m.Content {
		if b.Type == "text" {
			line := strings.TrimSpace(strings.Split(b.Text, "\n")[0])
			if line != "" {
				if len(line) > 80 {
					return line[:80] + "…"
				}
				return line
			}
		}
	}
	return ""
}

// validSessionRef reports whether ref has the syntax of a session reference: "last", "latest", a full "s_<id>", or an
// alphanumeric ULID/id prefix.
func validSessionRef(ref string) bool {
	if ref == "last" || ref == "latest" {
		return true
	}
	if store.ValidSessionID(proto.SessionID(ref)) {
		return true
	}
	if ref == "" || len(ref) > 62 {
		return false
	}
	for _, r := range ref {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z') {
			return false
		}
	}
	return true
}

func sessionRecency(s proto.SessionInfo) time.Time {
	if s.LastTurnAt != nil && s.LastTurnAt.After(s.Created) {
		return *s.LastTurnAt
	}
	return s.Created
}

// resolveSessionID resolves ref ("last", "latest", an exact session ID, or a unique ULID prefix with or without "s_")
// against stateDir's session store. For "last" and "latest" it prefers the most recent non-subagent session in ws,
// falling back to the most recent non-subagent session globally when ws has none.
func resolveSessionID(stateDir, ws, ref string) (proto.SessionID, error) {
	st, err := store.Open(stateDir)
	if err != nil {
		return "", err
	}
	ids, err := st.Sessions()
	if err != nil {
		return "", err
	}
	if ref == "last" || ref == "latest" {
		var infos []proto.SessionInfo
		for _, id := range ids {
			info, ok := readSessionInfo(st, id)
			if !ok || info.Parent != "" {
				continue
			}
			infos = append(infos, info)
		}
		if len(infos) == 0 {
			return "", fmt.Errorf("session %q not found (no sessions recorded)", ref)
		}
		slices.SortFunc(infos, func(a, b proto.SessionInfo) int {
			return cmp.Or(
				sessionRecency(b).Compare(sessionRecency(a)),
				b.Created.Compare(a.Created),
				cmp.Compare(b.ID, a.ID),
			)
		})
		if ws != "" {
			wantWS := evalOrClean(ws)
			for _, info := range infos {
				if evalOrClean(info.Workspace) == wantWS {
					return info.ID, nil
				}
			}
		}
		return infos[0].ID, nil
	}

	if store.ValidSessionID(proto.SessionID(ref)) && slices.Contains(ids, proto.SessionID(ref)) {
		return proto.SessionID(ref), nil
	}

	hasPrefixS := strings.HasPrefix(ref, "s_") || strings.HasPrefix(ref, "S_")
	bareRef := ref
	if hasPrefixS {
		bareRef = ref[2:]
	}
	var matches []proto.SessionID
	for _, id := range ids {
		bareID := strings.TrimPrefix(string(id), "s_")
		if strings.HasPrefix(bareID, bareRef) {
			matches = append(matches, id)
		}
	}
	if len(matches) == 0 {
		upperRef := strings.ToUpper(bareRef)
		for _, id := range ids {
			bareID := strings.TrimPrefix(string(id), "s_")
			if strings.HasPrefix(strings.ToUpper(bareID), upperRef) {
				matches = append(matches, id)
			}
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("session %q not found", ref)
	case 1:
		return matches[0], nil
	default:
		var names []string
		for _, id := range slices.Backward(matches) {
			names = append(names, string(id))
			if len(names) == 8 && len(matches) > 8 {
				names = append(names, fmt.Sprintf("… +%d more", len(matches)-8))
				break
			}
		}
		return "", fmt.Errorf("session prefix %q is ambiguous (%s)", ref, strings.Join(names, ", "))
	}
}

func sessionsShowCmd(args []string, stdout, stderr io.Writer) int {
	const showUsage = "tack sessions show [-config FILE] <session>"
	fs := flag.NewFlagSet("sessions show", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if code, ok := parseFlags(fs, args, argSpec{cmd: "tack sessions show", usage: showUsage, minArgs: 1, maxArgs: 1}, stdout, stderr); !ok {
		return code
	}
	ref := fs.Arg(0)
	if !validSessionRef(ref) {
		fmt.Fprintf(stderr, "tack sessions show: %q is not a session id\n", ref)
		return exitUsage
	}
	stateDir, err := usageStateDir(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions show:", err)
		return exitError
	}
	id, err := resolveSessionID(stateDir, gitRoot(), ref)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions show:", err)
		return exitError
	}
	st, err := store.Open(stateDir)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions show:", err)
		return exitError
	}
	evs, err := st.Events(id, 0)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions show:", err)
		return exitError
	}
	return printSessionShow(id, evs, stdout)
}

func printSessionShow(id proto.SessionID, evs []proto.Event, stdout io.Writer) int {
	var (
		created             proto.SessionCreated
		createdAt           time.Time
		mode                proto.Mode
		turns, toolCalls    int
		promptToks, outToks int
		prompts             []string
		promptSeqs          []int64
		turnOpen, held      bool
		heldCommands        []string
	)
	for _, ev := range evs {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch m := v.(type) {
		case proto.SessionCreated:
			created = m
			createdAt = ev.Time
			mode = m.Mode
		case proto.ModeChanged:
			mode = m.Mode
		case proto.UserMessage:
			prompts = append(prompts, sessionPromptTitle(m))
			promptSeqs = append(promptSeqs, ev.Seq)
			turnOpen = true
		case proto.TurnEnd:
			turns++
			turnOpen = false
		case proto.ToolCall:
			toolCalls++
		case proto.Usage:
			promptToks += m.Prompt
			outToks += m.Output
		case proto.SessionHeld:
			held = true
			heldCommands = slices.Clone(m.Commands)
		case proto.SessionReleased:
			held = false
			heldCommands = nil
		}
	}
	status := proto.StatusIdle
	switch {
	case held:
		status = proto.StatusHeld
	case turnOpen:
		status = proto.StatusInterrupted
	}
	fmt.Fprintf(stdout, "session:    %s\n", id)
	fmt.Fprintf(stdout, "status:     %s\n", status)
	fmt.Fprintf(stdout, "workspace:  %s\n", created.Workspace)
	fmt.Fprintf(stdout, "model:      %s\n", created.Model)
	fmt.Fprintf(stdout, "mode:       %s\n", mode)
	if !createdAt.IsZero() {
		fmt.Fprintf(stdout, "created:    %s\n", createdAt.Local().Format(time.DateTime))
	}
	if created.ForkOf != "" {
		fmt.Fprintf(stdout, "fork of:    %s @ seq %d\n", created.ForkOf, created.ForkAt)
	}
	if created.Parent != "" {
		fmt.Fprintf(stdout, "parent:     %s\n", created.Parent)
	}
	fmt.Fprintf(stdout, "events:     %d (%d turns, %d tool calls)\n", len(evs), turns, toolCalls)
	if promptToks > 0 || outToks > 0 {
		fmt.Fprintf(stdout, "tokens:     %d prompt, %d output\n", promptToks, outToks)
	}
	if held && len(heldCommands) > 0 {
		fmt.Fprintln(stdout, "held commands:")
		for _, c := range heldCommands {
			fmt.Fprintf(stdout, "  %s\n", strconv.QuoteToASCII(c))
		}
	}
	if len(prompts) > 0 {
		fmt.Fprintln(stdout, "prompts:")
		for i, p := range prompts {
			fmt.Fprintf(stdout, "  seq %d: %s\n", promptSeqs[i], p)
		}
	}
	return exitOK
}

func sessionsAttachCmd(args []string, stdout, stderr io.Writer) int {
	const attachUsage = "tack sessions attach [-config FILE] <session>"
	fs := flag.NewFlagSet("sessions attach", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if code, ok := parseFlags(fs, args, argSpec{cmd: "tack sessions attach", usage: attachUsage, minArgs: 1, maxArgs: 1}, stdout, stderr); !ok {
		return code
	}
	ref := fs.Arg(0)
	if !validSessionRef(ref) {
		fmt.Fprintf(stderr, "tack sessions attach: %q is not a session id\n", ref)
		return exitUsage
	}
	stateDir, err := usageStateDir(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions attach:", err)
		return exitError
	}
	id, err := resolveSessionID(stateDir, gitRoot(), ref)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions attach:", err)
		return exitError
	}
	if !interactive() {
		fmt.Fprintln(stderr, "tack sessions attach: the screen needs a terminal")
		return exitUsage
	}
	return runTUI(*cfgPath, "", id, stdout, stderr)
}

func sessionsForkCmd(args []string, stdout, stderr io.Writer) int {
	const forkUsage = "tack sessions fork [-config FILE] <session> [seq]"
	fs := flag.NewFlagSet("sessions fork", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if code, ok := parseFlags(fs, args, argSpec{cmd: "tack sessions fork", usage: forkUsage, minArgs: 1, maxArgs: 2}, stdout, stderr); !ok {
		return code
	}
	ref := fs.Arg(0)
	if !validSessionRef(ref) {
		fmt.Fprintf(stderr, "tack sessions fork: %q is not a session id\n", ref)
		return exitUsage
	}
	var atSeq int64
	if fs.NArg() == 2 {
		n, err := strconv.ParseInt(fs.Arg(1), 10, 64)
		if err != nil || n < 1 {
			fmt.Fprintf(stderr, "tack sessions fork: %q is not a valid seq\n", fs.Arg(1))
			return exitUsage
		}
		atSeq = n
	}
	stateDir, err := usageStateDir(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions fork:", err)
		return exitError
	}
	parent, err := resolveSessionID(stateDir, gitRoot(), ref)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions fork:", err)
		return exitError
	}
	st, err := store.Open(stateDir)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions fork:", err)
		return exitError
	}
	if atSeq == 0 {
		evs, err := st.Events(parent, 0)
		if err != nil {
			fmt.Fprintln(stderr, "tack sessions fork:", err)
			return exitError
		}
		if len(evs) == 0 {
			fmt.Fprintf(stderr, "tack sessions fork: session %s has no events\n", parent)
			return exitError
		}
		atSeq = evs[len(evs)-1].Seq
	}
	// Prefer a running daemon when present; otherwise fork directly in the store.
	if c, err := daemon.Dial(stateDir, cliClient, nil, 0); err == nil {
		defer c.Close()
		var res proto.SessionForkResult
		if err := c.Call(proto.MethodSessionFork, proto.SessionForkParams{Session: parent, AtSeq: atSeq}, &res); err != nil {
			fmt.Fprintln(stderr, "tack sessions fork:", err)
			return exitError
		}
		fmt.Fprintln(stdout, res.Session)
		return exitOK
	}
	child := store.NewSessionID(time.Now())
	err = loop.Fork(st, parent, child, atSeq)
	if err != nil && !errors.Is(err, store.ErrForkNotDurable) {
		fmt.Fprintln(stderr, "tack sessions fork:", err)
		return exitError
	}
	if errors.Is(err, store.ErrForkNotDurable) {
		fmt.Fprintln(stderr, "tack sessions fork: warning:", err)
	}
	fmt.Fprintln(stdout, child)
	return exitOK
}

func sessionsExportCmd(args []string, stdout, stderr io.Writer) int {
	const exportUsage = "tack sessions export [-config FILE] <session>"
	fs := flag.NewFlagSet("sessions export", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if code, ok := parseFlags(fs, args, argSpec{cmd: "tack sessions export", usage: exportUsage, minArgs: 1, maxArgs: 1}, stdout, stderr); !ok {
		return code
	}
	ref := fs.Arg(0)
	if !validSessionRef(ref) {
		fmt.Fprintf(stderr, "tack sessions export: %q is not a session id\n", ref)
		return exitUsage
	}
	stateDir, err := usageStateDir(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions export:", err)
		return exitError
	}
	id, err := resolveSessionID(stateDir, gitRoot(), ref)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions export:", err)
		return exitError
	}
	st, err := store.Open(stateDir)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions export:", err)
		return exitError
	}
	evs, err := st.Events(id, 0)
	if err != nil {
		fmt.Fprintln(stderr, "tack sessions export:", err)
		return exitError
	}
	return writeSessionMarkdown(id, evs, stdout)
}

func writeSessionMarkdown(id proto.SessionID, evs []proto.Event, w io.Writer) int {
	toolNames := map[string]string{}
	fmt.Fprintf(w, "# Session %s\n\n", id)
	for _, ev := range evs {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch m := v.(type) {
		case proto.SessionCreated:
			fmt.Fprintf(w, "- **Workspace:** `%s`\n- **Model:** `%s`\n- **Mode:** `%s`\n- **Created:** %s\n\n",
				m.Workspace, m.Model, m.Mode, ev.Time.Local().Format(time.DateTime))
		case proto.UserMessage:
			fmt.Fprintln(w, "## User")
			fmt.Fprintln(w)
			for _, b := range m.Content {
				if b.Type == "text" && b.Text != "" {
					fmt.Fprintln(w, b.Text)
					fmt.Fprintln(w)
				}
			}
		case proto.AssistantMessage:
			var thinkings, texts []string
			for _, b := range m.Content {
				switch {
				case b.Type == "thinking" && strings.TrimSpace(b.Thinking) != "":
					thinkings = append(thinkings, strings.TrimSpace(b.Thinking))
				case b.Type == "redacted_thinking":
					thinkings = append(thinkings, "*(redacted thinking)*")
				case b.Type == "text" && strings.TrimSpace(b.Text) != "":
					texts = append(texts, b.Text)
				}
			}
			if len(thinkings) > 0 || len(texts) > 0 {
				fmt.Fprintln(w, "## Assistant")
				fmt.Fprintln(w)
				for _, th := range thinkings {
					fmt.Fprintf(w, "<details><summary>Thinking</summary>\n\n%s\n\n</details>\n\n", th)
				}
				if len(texts) > 0 {
					fmt.Fprintln(w, strings.Join(texts, "\n\n"))
					fmt.Fprintln(w)
				}
			}
		case proto.ToolCall:
			toolNames[m.ID] = m.Name
			fmt.Fprintf(w, "### Tool: `%s`\n\n```json\n%s\n```\n\n", m.Name, strings.TrimSpace(string(m.Input)))
		case proto.ToolFinished:
			name := toolNames[m.ID]
			if name == "" {
				name = m.ID
			}
			fmt.Fprintf(w, "**Result (`%s`, %s):**\n\n```\n%s\n```\n\n", name, m.Outcome, strings.TrimRight(m.Result, "\n"))
		case proto.ErrorEvent:
			if m.Class == loop.NoticeClass {
				fmt.Fprintf(w, "> **Notice:** %s\n\n", m.Message)
			} else {
				retry := ""
				if m.Retrying {
					retry = ", retrying"
				}
				fmt.Fprintf(w, "> **Error (`%s`%s):** %s\n\n", m.Class, retry, m.Message)
			}
		case proto.Compaction:
			fmt.Fprintf(w, "### Compaction (`%s`)\n\n", m.Trigger)
			fmt.Fprintf(w, "- **Masked:** %d result(s) (%d → %d bytes)\n", len(m.Masked), m.Before, m.After)
			if m.Window > 0 {
				fmt.Fprintf(w, "- **Prompt:** %d / %d tokens\n", m.Prompt, m.Window)
			}
			fmt.Fprintln(w)
			if s := strings.TrimSpace(m.Summary); s != "" {
				fmt.Fprintf(w, "%s\n\n", s)
			}
		case proto.SessionHeld:
			fmt.Fprintln(w, "### Session Held")
			fmt.Fprintln(w)
			for _, cmd := range m.Commands {
				fmt.Fprintf(w, "- %s\n", strconv.QuoteToASCII(cmd))
			}
			fmt.Fprintln(w)
		case proto.SessionReleased:
			fmt.Fprintf(w, "> **Session Released** (by `%s`)\n\n", m.By)
		}
	}
	return exitOK
}
