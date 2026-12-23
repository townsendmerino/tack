// Package commands is the table of what the owner can do from the keyboard: each command's name, help and keys. A client
// builds its command list and key help from it, so the two cannot drift apart (ADR-009). It says what a command is called
// and which key runs it; running it is the client's.
package commands

// Scope is where a command's keys work. A key is unique within its scope and Global.
type Scope string

const (
	Global     Scope = "global"     // anywhere
	Session    Scope = "session"    // in the composer, with a session on screen
	Question   Scope = "question"   // while a permission question is open
	Transcript Scope = "transcript" // in the transcript: never a Question key, so moving about cannot answer one
)

// Command is one row of the table.
type Command struct {
	// Name identifies the command in every client; a Slash command is typed as "/" and it.
	Name  string
	Help  string
	Scope Scope
	// Slash says the composer takes the command by name.
	Slash bool
	// Keys are the terminal's keys for it, as shown to the owner.
	Keys []string
}

// All is the table, in the order lists show it. The caller may keep and change what it returns.
func All() []Command {
	return []Command{
		{Name: "help", Help: "list these commands", Scope: Global, Slash: true},
		{Name: "keys", Help: "list the keys", Scope: Global, Slash: true},
		{Name: "send-prompt", Help: "send the prompt; during a turn, queue it as a follow-up", Scope: Session, Keys: []string{"Enter"}},
		{Name: "new-line", Help: "start a new line in the prompt", Scope: Session, Keys: []string{"Alt+Enter", "Ctrl+J"}},
		{Name: "commands", Help: "offer commands, at the start of a prompt", Scope: Session, Keys: []string{"/"}},
		{Name: "paths", Help: "offer the workspace's paths", Scope: Session, Keys: []string{"@"}},
		{Name: "mode", Help: "change the mode; auto asks first", Scope: Session, Slash: true, Keys: []string{"Shift+Tab"}},
		{Name: "prompt-history", Help: "cycle earlier prompts when the composer is empty", Scope: Session, Keys: []string{"Up", "Down"}},
		{Name: "focus-transcript", Help: "move keyboard focus to the transcript", Scope: Session, Keys: []string{"Tab"}},
		{Name: "scroll-up", Help: "scroll the transcript up", Scope: Session, Keys: []string{"PgUp"}},
		{Name: "scroll-down", Help: "scroll the transcript down", Scope: Session, Keys: []string{"PgDn"}},
		{Name: "release", Help: "lift the hold the guard put on this session (it shows the commands that caused it)", Scope: Session, Slash: true},
		{Name: "cancel", Help: "end the running turn", Scope: Session, Slash: true, Keys: []string{"Esc"}},
		{Name: "steer", Help: "send text to the running turn, taken at its next step", Scope: Session, Slash: true, Keys: []string{"Ctrl+S"}},
		{Name: "send", Help: "start a waiting follow-up now: /send f1", Scope: Session, Slash: true},
		{Name: "drop", Help: "drop a waiting follow-up: /drop f1", Scope: Session, Slash: true},
		{Name: "todos", Help: "show or hide the todos pane: the model's task list", Scope: Session, Slash: true},
		{Name: "inspector", Help: "show or hide the inspector pane: requests, window fill and what the prompt holds", Scope: Session, Slash: true},
		{Name: "changes", Help: "show or hide the changes pane: the files its edits and writes changed", Scope: Session, Slash: true},
		{Name: "sessions", Help: "open the session picker to switch or start a session", Scope: Session, Slash: true},
		{Name: "new", Help: "start a new session in this workspace", Scope: Session, Slash: true},
		{Name: "quit", Help: "leave the screen, as a bare exit or quit does; the session runs on", Scope: Global, Slash: true, Keys: []string{"Ctrl+C", "Ctrl+D"}},
		{Name: "exit", Help: "leave the screen, as /quit does", Scope: Global, Slash: true},
		{Name: "allow", Help: "allow the call once", Scope: Question, Keys: []string{"a"}},
		{Name: "allow-session", Help: "allow it for the session", Scope: Question, Keys: []string{"s"}},
		{Name: "deny", Help: "deny it", Scope: Question, Keys: []string{"d"}},
		{Name: "edit-rule", Help: "edit the rule that allowing for the session adds", Scope: Question, Keys: []string{"e"}},
		{Name: "step-up", Help: "select previous transcript step", Scope: Transcript, Keys: []string{"Up", "k"}},
		{Name: "step-down", Help: "select next transcript step", Scope: Transcript, Keys: []string{"Down", "j"}},
		{Name: "toggle-fold", Help: "fold or unfold the selected step", Scope: Transcript, Keys: []string{"Space", "Left", "Right"}},
		{Name: "open-step", Help: "expand the selected step's full output", Scope: Transcript, Keys: []string{"Enter", "o"}},
		{Name: "toggle-all", Help: "expand all or collapse all foldable steps", Scope: Transcript, Keys: []string{"x"}},
		{Name: "jump-step", Help: "jump to first (g) or latest (G) step", Scope: Transcript, Keys: []string{"g", "G"}},
		{Name: "focus-composer", Help: "return focus to the composer", Scope: Transcript, Keys: []string{"Tab", "i", "Esc"}},
	}
}
