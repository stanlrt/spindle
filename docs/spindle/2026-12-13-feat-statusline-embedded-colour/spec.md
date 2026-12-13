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
2. The normal progress line has no colour. Only alerts are coloured, so a
   healthy run reads as grey text next to a coloured statusline.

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
- R4. With colour on, the normal progress line is cyan (`\x1b[36m`), the done
  line is green (`\x1b[32m`) and the abandoned line is grey (`\x1b[90m`).
  Alerts keep their colours (yellow idle, late and queued; red needs-you).
  Colour wraps the fitted line, so width fitting is unchanged. With colour
  off (`NO_COLOR`, or not a terminal outside statusline wiring) the line has
  no escape codes.
- R5. The design spec (`docs/specs/2026-12-13-spindle-design.md`, the
  statusline colour bullet) and the README describe R1 to R4, including how a
  custom statusline embeds spindle: run `spindle statusline` with the
  harness stdin JSON on stdin and the width in `COLUMNS`; empty output means
  no line.
