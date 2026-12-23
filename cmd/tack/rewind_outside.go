package main

import (
	"context"
	"path/filepath"
	"time"

	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/shell"
	snap "github.com/townsendmerino/tack/internal/snapshot"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/tools"
)

// editKitWithPostSnapshots wraps an editKit builder so that whenever a session runs a snapshotted bash command, a
// post-command snapshot is recorded in the workspace's shadow repository (snapshot.Shadow.RecordAfter). That post-state
// lets `tack rewind` detect files modified or created outside tack after the session.
func editKitWithPostSnapshots(base func(string, sandbox.Target) (core.EditKit, error), stateDir string, snapshots bool, maxBytes int64) func(string, sandbox.Target) (core.EditKit, error) {
	if !snapshots {
		return base
	}
	return func(root string, group sandbox.Target) (core.EditKit, error) {
		kit, err := base(root, group)
		if err != nil || kit.Shell == nil || kit.Engine == nil {
			return kit, err
		}
		kit.Shell = postSnapshotShell{
			inner:  kit.Shell,
			engine: kit.Engine,
			shadow: snap.New(stateDir, root, maxBytes),
		}
		return kit, nil
	}
}

type postSnapshotShell struct {
	inner  tools.Shell
	engine *perms.Engine
	shadow *snap.Shadow
}

func (s postSnapshotShell) Run(ctx context.Context, command string, limit time.Duration) (shell.Result, error) {
	snapshotted := s.engine != nil && s.engine.Snapshotted
	res, err := s.inner.Run(ctx, command, limit)
	if snapshotted {
		s.shadow.RecordAfter(context.WithoutCancel(ctx))
	}
	return res, err
}

// shadowChangedOutside returns the paths among changes (the paths a shadow-git rewind would restore or remove) that
// differ on disk from the state tack left at the end of the session: the latest recorded post-command snapshot (or
// completed rewind), overlaid with any later edit/write ToolFinished.After handles. When the session has no recorded
// post-state (for example, an older log or an un-snapshotted bash command after the last snapshot), it returns nil.
func shadowChangedOutside(ctx context.Context, stateDir, ws string, shadow *snap.Shadow, events []proto.Event, changes []snap.Change) []string {
	finishTimes := map[string]time.Time{}
	for _, ev := range events {
		if ev.Type != proto.EvToolFinished {
			continue
		}
		if v, err := ev.Decode(); err == nil {
			if fin, ok := v.(proto.ToolFinished); ok && fin.ID != "" {
				finishTimes[fin.ID] = ev.Time
			}
		}
	}

	editPaths := map[string][]string{}
	fileOverrides := map[string]string{}
	baseSnap := ""
	unknownSinceBase := false

	for _, ev := range events {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch e := v.(type) {
		case proto.Checkpoint:
			if e.Workspace != ws {
				continue
			}
			if len(e.Files) > 0 {
				for _, f := range e.Files {
					editPaths[e.ID] = append(editPaths[e.ID], f.Path)
				}
				continue
			}
			afterID := ""
			if e.Snapshot != "" {
				afterID = shadow.AfterBetween(e.Snapshot, ev.Time, finishTimes[e.ID])
			}
			if afterID != "" {
				baseSnap = afterID
				unknownSinceBase = false
			} else {
				baseSnap = ""
				unknownSinceBase = true
			}
			clear(fileOverrides)
		case proto.ToolFinished:
			if e.After == "" {
				continue
			}
			for _, p := range editPaths[e.ID] {
				fileOverrides[p] = e.After
			}
		case proto.Rewind:
			if e.Workspace == ws && e.Snapshot != "" {
				baseSnap = e.Snapshot
				unknownSinceBase = false
				clear(fileOverrides)
			}
		}
	}

	if (baseSnap == "" || unknownSinceBase) && len(fileOverrides) == 0 {
		return nil
	}

	diffFromBase := map[string]bool{}
	haveBase := false
	if baseSnap != "" && !unknownSinceBase {
		if postDiff, err := shadow.Changes(ctx, baseSnap); err == nil {
			haveBase = true
			for _, c := range postDiff {
				diffFromBase[c.Path] = true
				diffFromBase[filepath.ToSlash(c.Path)] = true
			}
		}
	}

	var tree *imageTree
	if len(fileOverrides) > 0 {
		if t, err := openImageTree(ws, stateDir); err == nil {
			tree = t
			defer tree.close()
		}
	}

	seen := map[string]bool{}
	var out []string
	for _, c := range changes {
		if seen[c.Path] {
			continue
		}
		seen[c.Path] = true
		sp := filepath.ToSlash(c.Path)
		if _, ok := fileOverrides[sp]; ok && tree != nil {
			if len(tree.changedOutside([]string{sp}, fileOverrides)) > 0 {
				out = append(out, c.Path)
			}
			continue
		}
		if haveBase && (diffFromBase[c.Path] || diffFromBase[sp]) {
			out = append(out, c.Path)
		}
	}
	return out
}

// lastRecorded maps each path an edit or write changed to what the last such call left there: the handle of its content, or
// proto.FileAbsent (ToolFinished.After). A call whose finish recorded none (a log from before it was recorded, or a call that
// never finished) leaves its path out, so a rewind has nothing to compare and says nothing about it.
func lastRecorded(events []proto.Event) map[string]string {
	paths := map[string][]string{} // tool call id -> the files its checkpoint names
	after := map[string]string{}
	for _, ev := range events {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch e := v.(type) {
		case proto.Checkpoint:
			for _, f := range e.Files {
				paths[e.ID] = append(paths[e.ID], f.Path)
			}
		case proto.ToolFinished:
			if e.After == "" {
				continue
			}
			for _, p := range paths[e.ID] {
				after[p] = e.After
			}
		}
	}
	return after
}

// changedOutside is which of the paths a rewind would change no longer hold what the last recorded call left there: the file
// was edited, replaced, deleted or created by something other than tack since. A path with no record is not listed.
func (t *imageTree) changedOutside(changes []string, recorded map[string]string) []string {
	var out []string
	for _, p := range changes {
		want, ok := recorded[p]
		if !ok {
			continue
		}
		data, missing, big, err := t.current(p)
		switch {
		case err != nil || big:
			out = append(out, p) // not a file tack wrote, or too large to be the one it did
		case missing:
			if want != proto.FileAbsent {
				out = append(out, p)
			}
		case want == proto.FileAbsent || store.HandleOf(data) != want:
			out = append(out, p)
		}
	}
	return out
}
