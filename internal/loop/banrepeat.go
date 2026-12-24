package loop

import (
	"encoding/json"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/tools"
)

const maxStalledReadBans = 8

// banRepeatState tracks tool calls to exclude in the server's constrained grammar on the
// next request when Config.BanFailedRepeat is enabled:
//   - stepFailed holds calls that failed or were refused in the latest response (excluded on
//     the immediate retry only, so a later edit or test run unblocks commands and done);
//   - stalledReads holds read-only calls that already repeated with an unchanged result in the
//     current workspace state (cleared whenever any call changes a file).
type banRepeatState struct {
	guard        RepeatGuard
	stepFailed   []server.ExcludedCall
	stepKeys     map[string]bool
	stalledReads []server.ExcludedCall
	stalledKeys  map[string]string
}

func (b *banRepeatState) beginResponse() {
	b.stepFailed = b.stepFailed[:0]
	clear(b.stepKeys)
}

func (b *banRepeatState) observe(name string, input json.RawMessage, fin proto.ToolFinished, ran tools.Result, readOnly, doneRefused bool) {
	if changedAFile(name, ran) {
		b.stalledReads = b.stalledReads[:0]
		clear(b.stalledKeys)
		b.guard = RepeatGuard{}
		return
	}
	key := CallKey(name, input)
	unchanged, _ := b.guard.Observe(key, RepeatResult(fin.Result, ran.State))

	if fin.Outcome != proto.OutcomeOK || doneRefused {
		if b.stepKeys == nil {
			b.stepKeys = map[string]bool{}
		}
		if !b.stepKeys[key] {
			b.stepKeys[key] = true
			b.stepFailed = append(b.stepFailed, server.ExcludedCall{Name: name, Input: normCallInput(input)})
		}
	}
	if readOnly && fin.Outcome == proto.OutcomeOK && unchanged >= 1 {
		if b.stalledKeys == nil {
			b.stalledKeys = map[string]string{}
		}
		if _, exists := b.stalledKeys[key]; !exists {
			if len(b.stalledReads) >= maxStalledReadBans {
				evicted := CallKey(b.stalledReads[0].Name, b.stalledReads[0].Input)
				delete(b.stalledKeys, evicted)
				b.stalledReads = b.stalledReads[1:]
			}
			b.stalledKeys[key] = name
			b.stalledReads = append(b.stalledReads, server.ExcludedCall{Name: name, Input: normCallInput(input)})
		}
	}
}

func (b *banRepeatState) active() []server.ExcludedCall {
	if len(b.stepFailed) == 0 && len(b.stalledReads) == 0 {
		return nil
	}
	out := make([]server.ExcludedCall, 0, len(b.stepFailed)+len(b.stalledReads))
	seen := make(map[string]bool, len(b.stepFailed)+len(b.stalledReads))
	for _, c := range b.stepFailed {
		k := CallKey(c.Name, c.Input)
		if !seen[k] {
			seen[k] = true
			out = append(out, c)
		}
	}
	for _, c := range b.stalledReads {
		k := CallKey(c.Name, c.Input)
		if !seen[k] {
			seen[k] = true
			out = append(out, c)
		}
	}
	return out
}

func normCallInput(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if b, err := json.Marshal(v); err == nil {
			return b
		}
	}
	return raw
}
