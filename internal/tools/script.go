package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/townsendmerino/tack/internal/server"
)

// ScriptTool is code mode's tool name (Options.CodeMode; docs/tasks/task-harness-article-ideas-2026-11.md §1).
const ScriptTool = "run_script"

// scriptReadOnly is the tools a script may call: the read-only ones that only look at the workspace, its index or
// outputs already stored. A script gets those of them the session has, and nothing else, so every call inside it is one
// the session could already make without a question.
var scriptReadOnly = []string{"read", "glob", "grep", "search", "symbol", "recently_changed", "find_related", "read_output"}

const (
	// scriptWall bounds one script's run; scriptSteps bounds its Starlark steps, so a loop that calls nothing still ends.
	scriptWall  = 60 * time.Second
	scriptSteps = 5_000_000
)

// scriptTool runs a Starlark script whose functions are the session's read-only tools. Inside the script a tool's
// result is whole, with no cap; only what the script prints returns, under the loop's usual cap on a result. Each call
// inside counts toward the turn's tool-call budget (Result.Calls); limit, when set, says how many the turn has left.
// The calls and their whole outputs go back in Result.Outputs, which the loop redacts and stores.
type scriptTool struct {
	tools map[string]Tool
	names []string // sorted, for the description and errors
	limit func(ctx context.Context) (int, bool)
}

func newScriptTool(all []Tool, limit func(context.Context) (int, bool)) scriptTool {
	st := scriptTool{tools: map[string]Tool{}, limit: limit}
	for _, t := range all {
		n := t.Spec().Name
		if t.ReadOnly() && slices.Contains(scriptReadOnly, n) {
			st.tools[n] = t
			st.names = append(st.names, n)
		}
	}
	slices.Sort(st.names)
	return st
}

func (scriptTool) ReadOnly() bool { return true }

func (scriptTool) Spec() server.Tool {
	return server.Tool{Name: ScriptTool,
		Description: "Run a Starlark script. The read-only tools are functions taking their inputs as keyword arguments " +
			"(read(path=\"a.go\", offset=1, limit=40)); each returns its whole result as a string. Only what the script " +
			"prints is returned, so print the lines that matter.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"script":{"type":"string"}},"required":["script"]}`)}
}

func (t scriptTool) Run(ctx context.Context, ws *Workspace, input json.RawMessage) (Result, error) {
	var in struct {
		Script string `json:"script"`
	}
	if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Script) == "" {
		return errorf("run_script needs a script"), nil
	}
	left := -1 // no limit
	if t.limit != nil {
		if n, ok := t.limit(ctx); ok {
			left = n
		}
	}
	ctx, cancel := context.WithTimeout(ctx, scriptWall)
	defer cancel()

	var printed, log strings.Builder
	calls := 0
	thread := &starlark.Thread{Name: ScriptTool, Print: func(_ *starlark.Thread, msg string) {
		printed.WriteString(msg)
		printed.WriteByte('\n')
	}}
	thread.SetMaxExecutionSteps(scriptSteps)
	stop := context.AfterFunc(ctx, func() { thread.Cancel("the script ran past its time") })
	defer stop()

	predeclared := starlark.StringDict{}
	for _, name := range t.names {
		tool := t.tools[name]
		predeclared[name] = starlark.NewBuiltin(name, func(th *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if len(args) > 0 {
				return nil, fmt.Errorf("%s: pass its inputs as keyword arguments, as %s(path=...)", name, name)
			}
			if left >= 0 && calls >= left {
				return nil, errors.New("the turn's tool-call budget is spent")
			}
			m := map[string]any{}
			for _, kv := range kwargs {
				v, err := toGo(kv[1])
				if err != nil {
					return nil, fmt.Errorf("%s: %s: %v", name, kv[0].(starlark.String).GoString(), err)
				}
				m[string(kv[0].(starlark.String))] = v
			}
			raw, _ := json.Marshal(m)
			calls++
			r, err := tool.Run(ctx, ws, raw)
			if err != nil {
				return nil, fmt.Errorf("%s: %v", name, err)
			}
			fmt.Fprintf(&log, "### %s %s\n%s\n\n", name, raw, r.Text)
			return starlark.String(r.Text), nil
		})
	}
	opts := &syntax.FileOptions{While: true, TopLevelControl: true, GlobalReassign: true, Set: true}
	_, err := starlark.ExecFileOptions(opts, thread, "script.star", in.Script, predeclared)
	out := printed.String()
	if out == "" {
		out = "(the script printed nothing)\n"
	}
	res := Result{Text: out, Calls: calls, Outputs: log.String()}
	if err != nil {
		msg := err.Error()
		var ee *starlark.EvalError
		if errors.As(err, &ee) {
			msg = ee.Backtrace()
		}
		res.Text, res.IsError = "error: the script failed: "+msg+"\n\nprinted before it failed:\n"+out, true
	}
	return res, nil
}

// toGo converts a keyword argument to the JSON value a tool's input takes.
func toGo(v starlark.Value) (any, error) {
	switch x := v.(type) {
	case starlark.String:
		return string(x), nil
	case starlark.Int:
		n, ok := x.Int64()
		if !ok {
			return nil, errors.New("an integer too large")
		}
		return n, nil
	case starlark.Bool:
		return bool(x), nil
	case starlark.NoneType:
		return nil, nil
	case *starlark.List:
		out := make([]any, 0, x.Len())
		for i := range x.Len() {
			e, err := toGo(x.Index(i))
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		return out, nil
	}
	return nil, fmt.Errorf("a %s, where a string, integer, boolean or list is wanted", v.Type())
}
