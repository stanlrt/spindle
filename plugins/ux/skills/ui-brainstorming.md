# UI Brainstorming & Visual Mockups

Use visual mockups during brainstorming to align on layout, hierarchy, states, and interaction details before locking a UI/UX spec or writing product code.

## 1. Explicitly Offer Visual Mockups

Before finalizing any spec that adds or modifies UI, layout, forms, sheets, modals, navigation, or user flows:

- **Offer visual mockups explicitly** in concise plain text or your native question tool before proposing the final design.
- **Recommend mockups by default** unless the change is purely copy-only or visually trivial.
- If the human declines mockups, record that decision in `## Decisions` and proceed with the spec and structured userflows.

## 2. Build Standalone Interactive HTML/CSS Mockups

When mockups are accepted:

- Write standalone, self-contained HTML/CSS (and minimal inline JS for state toggles/interactions) under the change's `docs/spindle/.../mocks/` directory.
- **Never edit product code during brainstorming.** Keep all prototype files inside `docs/spindle/.../mocks/`.
- **Mirror the repository's design system:** inspect existing tokens, styles, typography, spacing, color palette, borders, radii, and component patterns so the mockup reflects the real product rather than generic wireframes.
- **Cover key UI states:** include interactive toggles or distinct views for **empty**, **loading**, **error** (showing plain-language feedback and recovery that preserves user input), and **populated** states, plus responsive behavior across narrow and wide viewports where relevant.

## 3. Preview, Verify & Share

- **Self-verify first in a real browser:** when the repository configures a `browser` capability tool (under `[capabilities]` in `.spindle.toml`), inspect the mockup files in the real browser across light/dark themes, narrow/wide viewports, and interactive/error states before sharing.
- **Serve and verify with `spindle preview`:** run `spindle preview docs/spindle/.../mocks` (use `--open` on a local desktop if you want it opened in the OS browser, `--local` / `--remote` to override environment detection, or `--json` for structured output; custom publishers can be configured via `SPINDLE_PREVIEW_URL_CMD`). `spindle preview` automatically binds strictly to `127.0.0.1`, detects local vs. remote/SSH/headless/container sessions, walks the HTTPS tunnel ladder (`SPINDLE_PREVIEW_URL_CMD`, `cloudflared`, `tailscale funnel`, `ngrok`), verifies TLS 1.2+, `200 OK`, `text/html`, and mockup HTML markers with retries (falling back to an explicit `ssh -L` port-forward command if outbound tunnels are unavailable), and cleans up both the server and tunnel on exit or idle timeout.
- **Verify the printed preview URL in a real browser (when available):** when a `browser` capability tool is configured, open the exact URL printed by `spindle preview` and confirm zero TLS/certificate/network errors and a non-empty rendered DOM before sharing it with the human.
- **Safety & lifecycle:** keep mockups strictly synthetic (never include real user data, tokens, or secrets, especially over a temporary public tunnel), iterate until the human approves the design, and stop `spindle preview` (Ctrl-C / SIGTERM) once review finishes.

## 4. Record Approved Artifacts & Real-Component Previews

- Record all approved mockup file paths in the spec (alongside the structured userflows from `skills/userflow-spec.md`) so builders and reviewers share the exact visual target.
- If the human wants a live preview route, sandbox page, or story built from real product components, **make that the first implementation task** in the task graph rather than editing product code during brainstorming.
