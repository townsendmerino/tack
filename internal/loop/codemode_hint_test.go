package loop

import (
	"testing"

	"github.com/townsendmerino/tack/internal/tools"
)

// TestCodeModeHintShowsOnlyWithTheScriptTool: the hint line ends the system prompt only when the hint is on and the
// session has run_script; otherwise the prompt is SystemPrompt or EditSystemPrompt byte for byte.
func TestCodeModeHintShowsOnlyWithTheScriptTool(t *testing.T) {
	withScript := tools.New(tools.Options{CodeMode: true})
	without := tools.New(tools.Options{})
	for _, c := range []struct {
		name string
		hint bool
		set  *tools.Set
		edit bool
		want string
	}{
		{"off, no script tool", false, without, false, SystemPrompt},
		{"off, with the script tool", false, withScript, false, SystemPrompt},
		{"on, no script tool", true, without, false, SystemPrompt},
		{"on, with the script tool", true, withScript, false, SystemPrompt + "\n" + CodeModeHint},
		{"edit task, off", false, withScript, true, EditSystemPrompt},
		{"edit task, on", true, withScript, true, EditSystemPrompt + "\n" + CodeModeHint},
	} {
		s := New(Config{Tools: c.set, CodeModeHint: c.hint, EditTask: c.edit})
		if got := s.Conversation().System; got != c.want {
			t.Errorf("%s: system prompt\n%q\nwant\n%q", c.name, got, c.want)
		}
	}
}
