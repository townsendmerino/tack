package tui

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/townsendmerino/tack/internal/commands"
	"github.com/townsendmerino/tack/internal/proto"
)

// slashRuns is what each `/` command of the table (commands.All) does on this screen, by name. A run gets what follows the
// name, trimmed, and returns what the program should run next. They act on the screen and the session through the Backend;
// user-defined prompt templates (DESIGN §6.7) are not here.
func slashRuns() map[string]func(a *App, args string) tea.Cmd {
	runs := map[string]func(a *App, args string) tea.Cmd{
		"help": func(a *App, _ string) tea.Cmd {
			for _, c := range slashCommands() {
				a.Screen.note(slashLine(c))
			}
			return nil
		},
		"keys": func(a *App, _ string) tea.Cmd {
			for _, c := range commands.All() {
				if len(c.Keys) > 0 {
					a.Screen.note(keyLine(c))
				}
			}
			return nil
		},
		"mode": func(a *App, args string) tea.Cmd { return a.slashMode(args) },
		"sessions": func(a *App, _ string) tea.Cmd {
			if a.Pick == nil {
				a.Screen.note("· no session picker is available here")
				return nil
			}
			p := a.Pick()
			if p == nil {
				a.Screen.note("· no earlier sessions in this workspace")
				return nil
			}
			a.Picker = p
			return nil
		},
		"new": func(a *App, _ string) tea.Cmd { return a.newSession() },
		"release": func(a *App, _ string) tea.Cmd {
			if !a.Screen.held {
				a.Screen.note("· this session is not held")
				return nil
			}
			b := a.Backend
			return func() tea.Msg { return ReleasedMsg{Err: b.Release()} }
		},
		"cancel": func(a *App, _ string) tea.Cmd { return a.cancel() },
		"steer":  func(a *App, args string) tea.Cmd { return a.steer(strings.TrimSpace(args)) },
		"send":   func(a *App, args string) tea.Cmd { return a.followup(args, proto.FollowupSend) },
		"drop":   func(a *App, args string) tea.Cmd { return a.followup(args, proto.FollowupDrop) },
		"quit":   func(a *App, _ string) tea.Cmd { return a.leave() },
		"exit":   func(a *App, _ string) tea.Cmd { return a.leave() },
	}
	for _, p := range panes() {
		runs[p.name] = func(a *App, _ string) tea.Cmd {
			a.togglePane(p.name)
			return nil
		}
	}
	return runs
}

// slashMode handles `/mode [plan|ask|edits|auto]`, opening confirmAuto when switching to auto.
func (a *App) slashMode(args string) tea.Cmd {
	m := strings.TrimSpace(args)
	if m == "" {
		cur := cmp.Or(string(a.Screen.Status.Mode), string(proto.ModePlan))
		a.Screen.note("· mode is " + cur + " (use /mode plan|ask|edits|auto)")
		return nil
	}
	switch proto.Mode(m) {
	case proto.ModePlan, proto.ModeAsk, proto.ModeEdits:
		return a.setMode(proto.Mode(m), false)
	case proto.ModeAuto:
		a.confirmAuto = true
		return nil
	default:
		a.Screen.note("! unknown mode " + strconv.Quote(m) + " (use plan, ask, edits or auto)")
		return nil
	}
}

// newSession starts a fresh session in this workspace through App.Open (or Picker.Open when only Pick is wired).
func (a *App) newSession() tea.Cmd {
	open := a.Open
	if open == nil && a.Pick != nil {
		if p := a.Pick(); p != nil {
			open = p.Open
		}
	}
	if open == nil {
		a.Screen.note("· cannot start a new session here")
		return nil
	}
	return func() tea.Msg {
		b, err := open("")
		return OpenedMsg{Backend: b, Err: err}
	}
}

// slashCommands are the table's `/` commands, in its order.
func slashCommands() []commands.Command {
	return slices.DeleteFunc(commands.All(), func(c commands.Command) bool { return !c.Slash })
}

// slashLine is a `/` command as /help and the popup show it.
func slashLine(c commands.Command) string {
	line := "/" + c.Name + " — " + c.Help
	if len(c.Keys) > 0 {
		line += " (" + strings.Join(c.Keys, ", ") + ")"
	}
	return line
}

// keyLine is a command's keys as /keys shows them.
func keyLine(c commands.Command) string {
	line := strings.Join(c.Keys, ", ") + " — " + c.Help
	if c.Scope == commands.Question {
		line += " (while a question is open)"
	}
	return line
}

// slashCommand reads text as a command: a "/" and a name of lowercase letters, digits and hyphens, then nothing or a space or
// newline and arguments. A path such as /etc/hosts has a slash in its first word and is text, as is anything not starting
// with a slash.
func slashCommand(text string) (name, args string, ok bool) {
	if !strings.HasPrefix(text, "/") {
		return "", "", false
	}
	word, rest, _ := strings.Cut(text[1:], " ")
	if w, r, found := strings.Cut(word, "\n"); found {
		word, rest = w, r+" "+rest
	}
	if word == "" {
		return "", "", false
	}
	for i, r := range word {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' && i > 0 || r == '-' && i > 0) {
			return "", "", false
		}
	}
	return word, strings.TrimSpace(rest), true
}

// runSlash runs the command text names, and reports whether text was one. An unknown name is a note, and the caller keeps the
// text so a typo is not lost; nothing a command does is a prompt to the model.
func (a *App) runSlash(text string) (cmd tea.Cmd, handled, known bool) {
	name, args, ok := slashCommand(text)
	if !ok {
		return nil, false, false
	}
	if run, ok := slashRuns()[name]; ok {
		return run(a, args), true, true
	}
	a.Screen.note("! unknown command /" + name + "; /help lists them")
	return nil, true, false
}

// followup sends or drops the queued follow-up named in args.
func (a *App) followup(args, action string) tea.Cmd {
	id := strings.TrimSpace(args)
	if id == "" {
		a.Screen.note("· name the follow-up: /" + action + " f1")
		return nil
	}
	b := a.Backend
	return func() tea.Msg { return FollowupMsg{Err: b.Followup(id, action)} }
}

// leave quits the screen; the session runs on in the daemon.
func (a *App) leave() tea.Cmd {
	a.quit = true
	return tea.Quit
}

// isLeaveWord reports whether text is "exit" or "quit" alone, in any case: someone leaving the screen, not a question for
// the model. A longer prompt holding the word is sent as typed.

func isLeaveWord(text string) bool {
	w := strings.ToLower(strings.TrimSpace(text))
	return w == "exit" || w == "quit"
}
