package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime/metrics"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/townsendmerino/tack/internal/server"
)

// ScriptTool is code mode's tool name (Options.CodeMode; docs/tasks/task-harness-article-ideas-2026-11.md §1).
const ScriptTool = "run_script"

// scriptReadOnly is the tools a script may call: the read-only ones that only look at the workspace, its index or
// outputs already stored. A script gets those of them the session has, and nothing else.
var scriptReadOnly = []string{"read", "glob", "grep", "search", "symbol", "recently_changed", "find_related", "read_output"}

// ScriptBackstopMessage is in the error result of a script the memory backstop stopped (scriptAllocMax): a measured run
// whose run_script result contains it is found by it, and voided.
const ScriptBackstopMessage = "the memory backstop stopped the script"

const (
	// scriptWall bounds one script's run; scriptSteps bounds its Starlark steps, so a loop that calls nothing still ends.
	scriptWall  = 60 * time.Second
	scriptSteps = 5_000_000
	// scriptPrintMax and scriptOutputsMax cap what a script holds in memory: what it prints, and the calls' outputs kept
	// for the blob store. Past them the rest is dropped and a line says so. The loop's own cap on a result applies to
	// what it prints after this.
	scriptPrintMax   = 1 << 20
	scriptOutputsMax = 4 << 20
	// scriptArgItems and scriptArgBytes bound one call's arguments: values counted through every nesting, and the
	// input's JSON.
	scriptArgItems = 4096
	scriptArgBytes = 64 << 10
	// scriptAllocMax is a backstop against a script exhausting the daemon's memory, not a limit a script's outcome
	// should meet: it reads the process's cumulative heap allocations every scriptAllocEvery and at each call, so it
	// counts garbage and other sessions' and the inner tools' allocations too, and depends on load: a busy daemon can meet
	// it. A script it stops gets an error result whose text contains ScriptBackstopMessage, which is how a measured run so
	// stopped is found, so that it is voided; this code voids nothing. It bounds memory loosely: one Starlark operation
	// can allocate up to its own limit (1 GiB) before the next reading, so the peak is about twice the cap.
	scriptAllocMax   = 1 << 30
	scriptAllocEvery = 10 * time.Millisecond
)

// ErrBudgetSpent is an InnerCall's refusal of a call past the turn's or the session's tool-call budget.
var ErrBudgetSpent = errors.New("the tool-call budget is spent")

// InnerCall runs one tool call a script makes, as the loop runs a call of its own: the loop charges it to the budgets,
// refuses it past them (ErrBudgetSpent), and redacts its result before the script sees it.
type InnerCall func(ctx context.Context, name string, input json.RawMessage) (Result, error)

type innerCallKey struct{}

// WithInnerCall returns ctx carrying the loop's InnerCall for a run_script call. Without one, a script runs its calls
// directly, with no budget: only tests do.
func WithInnerCall(ctx context.Context, call InnerCall) context.Context {
	return context.WithValue(ctx, innerCallKey{}, call)
}

// scriptTool runs a Starlark script whose functions are the session's read-only tools. Inside the script a tool's
// result is what the tool returns, without the loop's cap on a result; an error result comes back as its "error: …"
// text. Only what the script prints returns, under the loop's cap. The calls and their outputs go back in
// Result.Outputs, which the loop redacts and stores; Result.Calls counts them.
type scriptTool struct {
	tools    map[string]Tool
	names    []string // sorted
	wall     time.Duration
	allocMax uint64
}

func newScriptTool(all []Tool) scriptTool {
	st := scriptTool{tools: map[string]Tool{}, wall: scriptWall, allocMax: scriptAllocMax}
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
			"(read(path=\"a.go\", offset=1, limit=40)); each returns its result as a string. Only what the script " +
			"prints is returned, so print the lines that matter.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"script":{"type":"string"}},"required":["script"]}`)}
}

// capped is a builder that keeps at most max bytes and says, once, that it dropped the rest.
type capped struct {
	b       strings.Builder
	max     int
	dropped bool
}

func (c *capped) write(s string) {
	if c.b.Len()+len(s) <= c.max {
		c.b.WriteString(s)
		return
	}
	if !c.dropped {
		cut := max(0, c.max-c.b.Len())
		for back := 0; back < utf8.UTFMax-1 && cut > 0 && !utf8.RuneStart(s[cut]); back++ { // never inside a character
			cut--
		}
		c.b.WriteString(s[:cut])
		c.b.WriteString(fmt.Sprintf("\n[… past %d bytes, the rest is not kept …]\n", c.max))
		c.dropped = true
	}
}

func (t scriptTool) Run(ctx context.Context, ws *Workspace, input json.RawMessage) (Result, error) {
	var in struct {
		Script string `json:"script"`
	}
	if err := json.Unmarshal(input, &in); err != nil || strings.TrimSpace(in.Script) == "" {
		return errorf("run_script needs a script"), nil
	}
	inner, ok := ctx.Value(innerCallKey{}).(InnerCall)
	if !ok {
		// Without the loop's InnerCall, inner calls would skip the budgets and the redaction: refuse.
		return errorf("run_script runs only in a session's turn"), nil
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, t.wall)
	defer cancel()
	// stopped says why the script's context ended: the turn was cancelled, or the script ran past its wall time.
	stopped := func() string {
		if parent.Err() != nil {
			return "the turn was cancelled"
		}
		return fmt.Sprintf("the script ran past its %s", t.wall)
	}

	printed := &capped{max: scriptPrintMax}
	log := &capped{max: scriptOutputsMax}
	calls := 0
	thread := &starlark.Thread{Name: ScriptTool, Print: func(_ *starlark.Thread, msg string) { printed.write(msg + "\n") }}
	thread.SetMaxExecutionSteps(scriptSteps)
	stop := context.AfterFunc(ctx, func() { thread.Cancel(stopped()) })
	defer stop()
	over := watchAllocs(ctx, t.allocMax, func() {
		thread.Cancel(fmt.Sprintf(ScriptBackstopMessage+": the daemon allocated more than %d MiB while it ran (process-wide, not this script alone)", t.allocMax>>20))
	})

	predeclared := starlark.StringDict{}
	for _, name := range t.names {
		predeclared[name] = starlark.NewBuiltin(name, func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if over() {
				return nil, fmt.Errorf(ScriptBackstopMessage+": the daemon allocated more than %d MiB while it ran (process-wide, not this script alone)", t.allocMax>>20)
			}
			if len(args) > 0 {
				return nil, fmt.Errorf("%s: pass its inputs as keyword arguments, as %s(path=...)", name, name)
			}
			m := map[string]any{}
			items := scriptArgItems
			for _, kv := range kwargs {
				k := string(kv[0].(starlark.String))
				v, err := toGo(kv[1], &items)
				if err != nil {
					return nil, fmt.Errorf("%s: %s: %v", name, k, err)
				}
				m[k] = v
			}
			raw, err := json.Marshal(m)
			if err != nil || len(raw) > scriptArgBytes {
				return nil, fmt.Errorf("%s: its arguments are over %d bytes, or not JSON", name, scriptArgBytes)
			}
			r, err := inner(ctx, name, raw)
			if errors.Is(err, ErrBudgetSpent) {
				log.write(fmt.Sprintf("### %s %s\nnot run: %v\n\n", name, raw, err))
				return nil, err
			}
			calls++
			if err != nil {
				if ctx.Err() != nil {
					err = errors.New(stopped())
				}
				log.write(fmt.Sprintf("### %s %s\nfailed: %v\n\n", name, raw, err))
				return nil, fmt.Errorf("%s: %v", name, err)
			}
			log.write(fmt.Sprintf("### %s %s\n%s\n\n", name, raw, r.Text))
			return starlark.String(r.Text), nil
		})
	}
	opts := &syntax.FileOptions{While: true, TopLevelControl: true, GlobalReassign: true, Set: true}
	_, err := starlark.ExecFileOptions(opts, thread, "script.star", in.Script, predeclared)
	out := printed.b.String()
	if out == "" {
		out = "(the script printed nothing)\n"
	}
	res := Result{Text: out, Calls: calls, Outputs: log.b.String()}
	if err != nil {
		msg := err.Error()
		if ee, ok := errors.AsType[*starlark.EvalError](err); ok {
			msg = ee.Backtrace()
		}
		res.Text, res.IsError = "error: the script failed: "+msg+"\n\nprinted before it failed:\n"+out, true
	}
	return res, nil
}

// toGo converts a keyword argument to the JSON value a tool's input takes. items is what the call's arguments may
// still hold, counted across every nested value, so a list repeated inside itself cannot multiply out; a range is
// refused before it is expanded, and so is a string longer than scriptArgBytes, a NaN or an infinity.
func toGo(v starlark.Value, items *int) (any, error) {
	if *items--; *items < 0 {
		return nil, fmt.Errorf("more than %d values in one call's arguments", scriptArgItems)
	}
	switch x := v.(type) {
	case starlark.String:
		if len(x) > scriptArgBytes {
			return nil, fmt.Errorf("a string of %d bytes, over %d", len(x), scriptArgBytes)
		}
		return string(x), nil
	case starlark.Int:
		n, ok := x.Int64()
		if !ok {
			return nil, errors.New("an integer too large")
		}
		return n, nil
	case starlark.Float:
		f := float64(x)
		switch {
		case math.IsNaN(f) || math.IsInf(f, 0):
			return nil, errors.New("a NaN or an infinity")
		case f == math.Trunc(f) && math.Abs(f) < 1<<53:
			return int64(f), nil
		}
		return f, nil
	case starlark.Bool:
		return bool(x), nil
	case starlark.NoneType:
		return nil, nil
	case *starlark.List, starlark.Tuple:
		xs := x.(starlark.Indexable)
		if xs.Len() > *items {
			return nil, fmt.Errorf("more than %d values in one call's arguments", scriptArgItems)
		}
		out := make([]any, 0, xs.Len())
		for i := range xs.Len() {
			e, err := toGo(xs.Index(i), items)
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		return out, nil
	case *starlark.Dict:
		if x.Len() > *items {
			return nil, fmt.Errorf("more than %d values in one call's arguments", scriptArgItems)
		}
		out := map[string]any{}
		for _, kv := range x.Items() {
			k, ok := kv[0].(starlark.String)
			if !ok {
				return nil, errors.New("a dict whose keys are not strings")
			}
			e, err := toGo(kv[1], items)
			if err != nil {
				return nil, err
			}
			out[string(k)] = e
		}
		return out, nil
	}
	return nil, fmt.Errorf("a %s, where a string, number, boolean, list, tuple or dict is wanted", v.Type())
}

// watchAllocs reads the process's cumulative heap allocations every scriptAllocEvery until ctx ends, and calls cancel
// once they have grown past max since it started. over reports whether they have, read now.
func watchAllocs(ctx context.Context, max uint64, cancel func()) (over func() bool) {
	sample := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}
	read := func() uint64 {
		metrics.Read(sample)
		return sample[0].Value.Uint64()
	}
	start := read()
	over = func() bool { return read()-start > max }
	go func() {
		tick := time.NewTicker(scriptAllocEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if over() {
					cancel()
					return
				}
			}
		}
	}()
	return over
}
