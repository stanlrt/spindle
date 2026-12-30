# Embedded statusline and a coloured progress line

Plan: docs/spindle/2026-12-13-feat-statusline-embedded-colour/plan.md

## Problem

1. A user statusline can show the spindle segment itself: it runs
   `spindle statusline` as one of its own parts (for example the
   cache-aware-status-line stack, `~/.claude/.statusline-stack`). Such a
   statusline must not be wrapped: its installer rewrites `statusLine.command`
   on update, and the user does not want spindle to own the command. Today
   `spindle doctor` warns "the statusline does not show spindle; run spindle
   install" for this setup, and `spindle install` wraps the command anyway.
2. The normal progress line has no colour and little shape. Only alerts are
   coloured, so a healthy run reads as grey text next to a coloured statusline.

## Requirements

- R1. The user config (user file only, like `[[statusline.wrapped]]`) accepts
  `[statusline] embedded = true`. It declares that the harness statusline
  command already shows the spindle segment. A repo layer that sets it is an
  error ("statusline: user config only", as today). The default is false.
- R2. When `embedded` is true and the statusline is not spindle's own command,
  `spindle doctor` reports the OK finding "statusline shows spindle (embedded
  in your own statusline command)" and does not warn. The statusline
  refresh-interval finding still follows when it applies. When `embedded` is
  false, doctor behaves as today.
- R3. When `embedded` is true and the statusline is a non-empty command that
  is not spindle's, `spindle install` leaves `statusLine.command` unchanged,
  stores no `[[statusline.wrapped]]` entry, and prints the note
  "statusline embeds spindle (statusline.embedded); left as is". It still
  sets the refresh interval as today. Every other statusline case behaves as
  today.
- R4. The statusline gets a new look (chosen by the user from previews).
  Layout, colour off (colour on adds the codes below, nothing else):
  - wide (>= 120): `◐ spindle ▰▰▰▰▰▰▰▰▱▱ 82% · ◆ batch 3/5 · ●●■ · → implement task 2.1 · $0.41`
  - medium (80-119): `◐ ▰▰▰▰▱ 82% · ◆ b3/5 · ●●■ · → implement 2.1`
  - narrow (< 80): `◐ 82% ●2 ■1`
  - Spinner: frames `◐ ◓ ◑ ◒`; the frame is the clock's Unix seconds mod 4,
    so it turns between refreshes.
  - Bar: 10 cells wide, 5 cells medium, none narrow; filled cells are
    round(percent / 10) (wide) or round(percent / 20) (medium); `▰` filled,
    `▱` empty.
  - Running: agents and jobs show apart. An agent is a running agent step
    (`●`, green); a job is a live command step such as tests or lint (`■`,
    yellow). For each kind with 1 to 5 running, outside narrow, the glyph
    repeats once per step (`●●■`). With more than 5 of a kind, and always in
    narrow, that kind shows as glyph and count (`●7`, `■2`). A kind with none
    is left out; with nothing running at all, `○` (grey). No word follows.
  - Colours: spinner cyan (36); filled cells and percent grey (90) below
    25 %, cyan (36) from 25 % to 89 %, green (32) from 90 %; empty cells grey;
    `◆` batch blue (34); agents green (32); jobs yellow (33); `→` next dim (2); cost
    magenta (35); `·` separators grey (90).
  - Done `✓ spindle done` / `✓ done`, bold green (`1;32`). Abandoned `✕ spindle abandoned`
    / `✕ abandoned`, grey. Needs-you `◉ spindle needs you: <reason>` /
    `◉ needs you`, red. Idle and late `⧗`, queued `⏵⏵`, yellow. No glyph has an emoji form.
  - Drop order as width shrinks: cost, next, batch, bar. Percent, running and
    alerts always stay. Width fitting measures the text without colour codes.
  - ASCII fallback: spinner `| / - \`, bar `#` and `-`, agent `*`, job `%`,
    nothing running `o`, batch `#`, next `>`, needs-you `!`, done `+`,
    abandoned `x`, idle and late `~`, queued `=`.
  - With colour off (`NO_COLOR`, or not a terminal outside statusline wiring)
    the line has no escape codes.
- R5. The design spec (`docs/specs/2026-12-13-spindle-design.md`, the
  statusline colour bullet) and the README describe R1 to R4, including how a
  custom statusline embeds spindle: run `spindle statusline` with the
  harness stdin JSON on stdin and the width in `COLUMNS`; empty output means
  no line.
