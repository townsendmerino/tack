# Proposal: keyboard navigation for the TUI and the macOS app

Status: **decided**, 2026-12-03 (§10; ADR-009). K0 and K1 are built; the rest is not. Read at tack `fadadb9`.

## 0. The question this answers

Can the owner run a whole session, in the terminal or in the app, without reaching for the pointer, and with the same
habits in both?

DESIGN has no keyboard scheme. §10 names the TUI's keys as they were built, §11.4 gives the app three (⌘↩ sends, ⎋
cancels, ⌥↩ steers), and the terminal mock (`docs/design/mocks/README.md`, principle 10) lists keys for a transcript
focus the TUI does not have. This proposal fixes one scheme for both clients before P4 starts, so the app is laid out
around it and not fitted with shortcuts afterwards.

What prompted it: the DreamCoder announcement (masteringemacs.org, November 2026), whose author treats keyboard and
pointer as equals: a command palette, jump-to-pane keys, and a view of which panes are working or blocked. Its tiling
window manager is not taken. It exists because a browser tab has no windows, and macOS already has them.

## 1. What exists, and what is missing

**Built in the TUI** (`internal/tui/app.go:typing`, `internal/tui/app.go:key`, `internal/tui/slash.go:commands`):
- The composer always has focus. Enter sends; Alt+Enter and Ctrl+J add a line; Shift+Tab changes mode; Esc ends the
  turn; Ctrl+C and Ctrl+D leave; PgUp and PgDn scroll.
- `@` opens a path popup (Up, Down, Tab or Enter to take one, Esc to close it).
- `/` commands: `/help`, `/cancel`, `/release`, `/quit`, `/exit`, and one per pane (`/todos`, `/inspector`,
  `/changes`).
- A question takes a, s, d and e (allow, allow for the session, deny, edit the rule).

**Missing:**
- **No way into the transcript.** Nothing can be selected, so nothing can be folded, opened or undone by key. The
  transcript does not fold yet either.
- **The mock's keys collide with the approval letters.** It uses `a` for "expand all" and `d` for "diff". A key
  pressed to expand the transcript as a question arrives would allow a command.
- **A question takes the next letter typed.** While a question is open, a single typed `a` or `s` answers it
  (`internal/tui/app.go:typing`). A question that opens while the owner is in the middle of a word is answered by
  that word's next a, s or d. Nothing delays it.
- **No list of keys.** `/help` lists commands, not keys.
- **The app has no scheme at all:** no palette, no way to move between the sidebar, transcript, composer and
  inspector, no way to reach a session that is waiting.
- **`session/list` cannot say a session is waiting on a question.** Its statuses are running, interrupted, held and
  idle (`internal/proto/methods.go:StatusRunning` and the three beside it). The sidebar's "waiting for approval" dot
  (§11.2) and the menu bar's count (§11.8) need it too.

## 2. Rules

1. **Everything a pointer can do, a key can do,** in both clients. The test is a whole session without the pointer:
   start it, prompt, answer a question, read a diff, undo a turn, switch session.
2. **No key that moves or shows something can grant something.** Navigation keys and approval keys never share a
   letter, and no chord answers a question from elsewhere on the screen. This is the keyboard's part of "content
   never grants anything": an accident must not grant anything either.
3. **Focus never moves on its own.** A question, a finished turn or a new session never takes focus from where the
   owner is typing. They show, and a key goes to them.
4. **One table of commands.** Each client's command list, key help and (in the app) menu bar are generated from it,
   so they cannot drift apart.
5. **The same word in both clients.** A command has one name; `/changes` in the TUI is "Changes" in the palette.
   Keys differ where the platforms differ (the Mac has ⌘; a terminal does not).
6. **Mac conventions before invention.** Where macOS or SwiftUI already has a key for something, the app uses it.
7. **Esc backs out one level.** A popup, then the transcript focus, then the running turn. It never does two at once.

## 3. The command table

- **One Go table** (proposed: `internal/commands`), one row per command: id, name, one-line help, scope, the TUI's
  key if it has one, the Mac's key if it has one.
- **Scopes:** `global`, `session`, `transcript`, `question`. A key is unique within its scope and within `global`.
- **The TUI reads it directly:** `/help`, the `/` popup and the new `/keys` list come from it. Today's
  `internal/tui/slash.go:commands` becomes rows.
- **The app gets it as generated Swift,** from the generator that already writes the protocol types
  (`tools/protogen`, ADR-001). The menu bar, the palette and the shortcuts sheet are built from it.
- **It is not protocol.** The daemon does not serve it, and a client compiles it in. Thin clients (CLAUDE.md) still
  holds: the table says what a command is called and which key runs it, and every command still acts through the
  daemon.
- **User prompt templates** (§6.7's slash commands) join the same list at run time, marked as the owner's own, with
  no key.

## 4. The TUI

**Two places focus can be:** the composer (as today, and where the TUI starts) and the transcript (new).

| key | in the composer | status |
|---|---|---|
| Enter · Alt+Enter, Ctrl+J | send (during a turn: queue a follow-up) · new line | built |
| Ctrl+S | steer the running turn with the composer's text | built |
| Shift+Tab | change mode (auto asks first) | built |
| Esc | close the popup, else end the turn | built |
| PgUp, PgDn | scroll the transcript | built |
| `@` · `/` | path popup · command popup, filtered as typed | `@` built; the `/` popup is new |
| Tab (no popup open) | move to the transcript | new |
| Up, Down (composer empty) | this session's earlier prompts | new |
| Ctrl+C, Ctrl+D | leave; the session runs on | built |

| key | in the transcript (all new) |
|---|---|
| Up, Down, or k, j | previous, next step |
| Left, Right, or Space | fold, unfold, toggle |
| Enter, or o | open the step: a command's raw output, a read's text |
| v | view the step's diff |
| x | expand all, collapse all |
| g, G | first step, latest step (G also resumes following) |
| u | undo the turn (asks first; `tack rewind` underneath) |
| Tab, i, or Esc | back to the composer |
| `/`, `@` | back to the composer, with that character typed |

- **The mock's keys change in three places:** expand all is `x` (was `a`), diff is `v` (was `d`), and Enter joins
  `o`. No transcript key is a, s, d or e (rule 2), and a test holds that (§8).
- **Folding comes first.** The transcript keys need the grouped, folding transcript the mocks describe, which needs
  a group id and kind on each tool call (`docs/design/mocks/README.md`, "What tack would need to emit"). This
  proposal adds nothing to that list.
- **New commands:** `/keys` (the keys, from the table), `/sessions` (the start picker §16.1 already plans, openable
  at any time).

## 5. The macOS app

**Every command is a menu item.** That gives three things for no extra work: the shortcut is shown where people look
for it, VoiceOver and Full Keyboard Access reach it, and the owner can rebind any of them in System Settings
(Keyboard, App Shortcuts) without tack having a keybinding editor.

**Letters always go to the composer.** Outside a text field, a typed character moves focus to the composer and is
typed there, so the owner can always just start typing. The one exception is a focused question (§6). So the
transcript's keys in the app are arrows, Space, Return and ⌘ chords, never bare letters.

| key | does |
|---|---|
| ⌘K | command palette: commands, sessions, workspaces, modes and models in one list, filtered as typed |
| ⌘N · ⇧⌘N · ⌘O | new session in this workspace · new window · open a workspace |
| ⇧⌘] · ⇧⌘[ | next, previous session in the sidebar |
| ⌘1 … ⌘9 | the first to ninth session of this workspace, as the sidebar lists them |
| ⇧⌘A | the next session with a question waiting; focus lands on the question |
| ⌘L | focus the composer |
| ⌃Tab · ⌃⇧Tab | next, previous area: sidebar, transcript, composer, inspector |
| ⌃⌘S · ⌃⌘I | show or hide the sidebar, the inspector (SwiftUI's own commands and keys) |
| ⌥⌘1 … ⌥⌘4 | inspector tab: Context, Changes, Todo, Usage |
| ⌘↩ · ⌥↩ | send · steer a running turn (§11.4) |
| ⇧Tab (in the composer) | change mode, as in the TUI |
| ⎋ · ⌘. | back out one level, ending the turn last · end the turn from anywhere |
| ↑ ↓ · ← → · Space · ↩ | in the transcript: step, fold and unfold, toggle, open |
| ⌘↑ · ⌘↓ | first step · latest step, and follow again |
| ⌘F | find in the transcript |
| ⌘/ | the shortcuts sheet, from the table |

- **Undo turn, Expand All and Collapse All** are menu items and palette commands with no default key. Undo asks
  first; ⌘Z stays the composer's text undo.
- **In the Changes tab:** ↑ ↓ move between hunks, ↩ opens the file in VS Code, and Revert Hunk is a menu item that
  asks first.
- **The sidebar is the map.** Its dots already say running, waiting, done and interrupted (§11.2). ⇧⌘A and ⌘1 … ⌘9
  are how the keyboard uses it.
- **The palette is the fallback.** Anything without a key is two or three typed letters away, and the palette shows
  each command's key beside it, which is how keys get learned.

## 6. Questions and approvals, in both clients

- **The same four letters:** a allow once, s allow for the session, d deny, e edit the rule. They are the TUI's
  today, and the app's buttons (§11.5) take the same ones.
- **In the app they work only while the question has focus.** ⇧⌘A, or ⌃Tab to it, then the letter. No global chord
  allows anything, so ⌘↩ meant for the composer can never approve a command that appeared a moment before.
- **In the TUI a question still takes its letters wherever focus is,** as built. There is one session on screen and
  the question is the thing waiting.
- **A short wait before a question takes keys:** for its first second on screen, a question ignores a, s, d and e in
  both clients, and shows that it is not ready. This makes the mid-word case in §1 much less likely. It does not close it:
  someone who types on past the second can still answer. In the TUI the time is the
  terminal layer's, as the in-flight clock's is, so the view stays a pure fold of events.
- **A notification's Allow and Deny (§11.8) are unchanged.** They are a deliberate click on a named command.

## 7. What it needs from the daemon

- **A way to list waiting questions.** Proposed: `session/list` entries gain `pending`, the number of open questions.
  A count, not a fifth status, because a waiting session is also running. This is a protocol change: its own PR, with
  the Swift types regenerated and a fixture.
- **Nothing else.** Focus, folding state, the palette and key handling are each client's own. Folding state is not
  an event: it changes nothing a second client should see.

## 8. Tests

- **Tier 0, on the table:**
  - no two commands share a key within a scope, or with `global`;
  - no `transcript` key is a `question` key (rule 2), shown to fail first by giving one command the key `a`;
  - every command has a name and help.
- **Tier 0, TUI:** `/help` and `/keys` list exactly the table's rows; a question younger than the wait ignores `a`,
  driven through `App.Update` with the clock the terminal layer supplies, not through the helper alone.
- **App:** every row with a Mac key has a menu item with that key; one UI test runs a whole session (rule 1) against
  the fake daemon (§11.10) with no pointer events.

## 9. Order and size

| step | what | size | when |
|---|---|---|---|
| K0 | the table; `/help` from it; `/keys`; the `/` popup | S | built 2026-12-03; the Mac's keys join the table with K4 |
| K1 | the wait before a question takes keys | S | built 2026-12-03 |
| K2 | `pending` on `session/list` | S | before the start picker, which can show it |
| K3 | transcript focus and its keys | M | with the folding transcript |
| K4 | the app's menu bar, palette and areas | M | P4, as the windows are laid out |
| K5 | the pointer-free UI test, the shortcuts sheet | S | P4's exit |

K0 to K2 are independent of each other. K1 is product code that touches approvals, so it waits for the owner's yes
like any other.

## 10. Decisions for the owner

Answered by Francis, 2026-12-03: the proposed choice on all but 3, where the wait is **fixed, about 1 s**.

1. **The palette's key:** ⌘K (proposed), or ⇧⌘P as in VS Code.
2. **Into the transcript, in the TUI:** Tab (proposed), or a chord such as Ctrl+T that leaves Tab free.
3. **The wait before a question takes keys:** 400 ms (proposed), longer, or none.
4. **Ending a turn with Esc:** one press, as built (proposed), or a second press within two seconds once a turn has
   run for more than a minute. A local turn costs minutes, so an accidental Esc costs more here than with a hosted
   model.
5. **Approval letters in the app:** only on a focused question (proposed), or also a global chord for "allow once"
   on the session in front.
6. **K1 now, ahead of the rest:** yes (proposed), or with K3.

## 11. Not in scope

A keybinding editor or a `[keys]` section in `config.toml`; Emacs or vi key sets beyond j and k; tiling or splitting
panes inside a window; chords with a leader key; a global hotkey (§11.8 has the quick prompt); the Qt app, which
would take the same table when `apps/linux/` starts.
