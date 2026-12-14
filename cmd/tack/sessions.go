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

// sessionsCmd is `tack sessions list|show|attach|fork|export` (DESIGN §10).
func sessionsCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: tack sessions list|show|attach|fork|export [flags] [args]")
		return exitUsage
	}
	sub := args[0]
	switch sub {
	case "list":
		return sessionsListCmd(args[1:], stdout, stderr)
	case "show":
		return sessionsShowCmd(args[1:], stdout, stderr)
	case "attach":
		return sessionsAttachCmd(args[1:], stdout, stderr)
	case "fork":
		return sessionsForkCmd(args[1:], stdout, stderr)
	case "export":
		return sessionsExportCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tack sessions: unknown command %q; want list, show, attach, fork or export\n", sub)
		return exitUsage
	}
}

func sessionsListCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sessions list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	wsFlag := fs.String("workspace", "", "filter to sessions in this workspace")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	ws := *wsFlag
	if ws != "" {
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

func sessionsShowCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sessions show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: tack sessions show [-config FILE] <session>")
		return exitUsage
	}
	id := proto.SessionID(fs.Arg(0))
	if !store.ValidSessionID(id) {
		fmt.Fprintf(stderr, "tack sessions show: %q is not a session id\n", id)
		return exitUsage
	}
	stateDir, err := usageStateDir(*cfgPath)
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
		case proto.TurnEnd:
			turns++
		case proto.ToolCall:
			toolCalls++
		case proto.Usage:
			promptToks += m.Prompt
			outToks += m.Output
		}
	}
	fmt.Fprintf(stdout, "session:    %s\n", id)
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
	if len(prompts) > 0 {
		fmt.Fprintln(stdout, "prompts:")
		for i, p := range prompts {
			fmt.Fprintf(stdout, "  seq %d: %s\n", promptSeqs[i], p)
		}
	}
	return exitOK
}

func sessionsAttachCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sessions attach", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: tack sessions attach [-config FILE] <session>")
		return exitUsage
	}
	id := proto.SessionID(fs.Arg(0))
	if !store.ValidSessionID(id) {
		fmt.Fprintf(stderr, "tack sessions attach: %q is not a session id\n", id)
		return exitUsage
	}
	if !interactive() {
		fmt.Fprintln(stderr, "tack sessions attach: the screen needs a terminal")
		return exitUsage
	}
	return runTUI(*cfgPath, "", id, stdout, stderr)
}

func sessionsForkCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sessions fork", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if err := fs.Parse(args); err != nil || fs.NArg() < 1 || fs.NArg() > 2 {
		fmt.Fprintln(stderr, "usage: tack sessions fork [-config FILE] <session> [seq]")
		return exitUsage
	}
	parent := proto.SessionID(fs.Arg(0))
	if !store.ValidSessionID(parent) {
		fmt.Fprintf(stderr, "tack sessions fork: %q is not a session id\n", parent)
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
	fs := flag.NewFlagSet("sessions export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: tack sessions export [-config FILE] <session>")
		return exitUsage
	}
	id := proto.SessionID(fs.Arg(0))
	if !store.ValidSessionID(id) {
		fmt.Fprintf(stderr, "tack sessions export: %q is not a session id\n", id)
		return exitUsage
	}
	stateDir, err := usageStateDir(*cfgPath)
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
			var texts []string
			for _, b := range m.Content {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					texts = append(texts, b.Text)
				}
			}
			if len(texts) > 0 {
				fmt.Fprintln(w, "## Assistant")
				fmt.Fprintln(w)
				fmt.Fprintln(w, strings.Join(texts, "\n\n"))
				fmt.Fprintln(w)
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
		}
	}
	return exitOK
}
