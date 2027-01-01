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
- **Serve for the human's actual environment (never guess):**
  - **Local desktop/laptop** (interactive GUI session, no `SSH_CONNECTION`/`SSH_TTY` and not headless): serve *only* `docs/spindle/.../mocks/` on `127.0.0.1:<ephemeral-port>` (never `0.0.0.0`), open it in the local browser when available (`open` / `xdg-open` / `start`), and give clickable `http://127.0.0.1:<port>/...` links.
  - **Remote, headless, SSH, container, or mobile viewer** (e.g., `SSH_CONNECTION`/`SSH_TTY` set, no GUI display, container, or the human is viewing from another device): never send bare `file://`, `127.0.0.1`, or unverified private LAN/VPN IPs. Serve *only* the static `mocks/` directory on `127.0.0.1:<ephemeral-port>` and walk an ordered transport ladder, stopping at the first transport that passes verification:
    1. A repository- or user-configured preview command/URL, if present.
    2. A CA-trusted HTTPS quick tunnel that requires no client VPN or login — prefer `cloudflared tunnel --url http://127.0.0.1:<port>` (installed binary, or via `bunx`/`npx`), falling back to public `tailscale funnel`, `ngrok`, or another standard HTTPS tunnel.
    3. A private LAN/VPN address *only* if the human explicitly confirms they are connected to that exact network.
    4. If outbound tunnels are blocked or unavailable, print an exact `ssh -L <port>:127.0.0.1:<port> <host>` port-forward command and/or share rendered browser screenshots.
- **Mandatory verify-and-retry gate before sending any URL:**
  - **Never send an unverified link.** Test the **exact URL you intend to give the human** (not just `127.0.0.1` or `file://`):
    1. **Strict HTTP(S) + body check:** run `curl -fsS --max-time 10` (with `--proto '=https' --tlsv1.2` for remote HTTPS URLs; never use `-k`/`--insecure`) and confirm `200 OK`, `Content-Type: text/html`, and a unique marker from the mockup HTML (not a tunnel warning, error page, or interstitial).
    2. **Real-browser check (when a browser capability is available):** open the **exact preview URL** in headless Chromium and confirm zero TLS/certificate/network errors and non-empty rendered DOM.
  - **Retry automatically on failure:** if any check fails, immediately tear down the broken server/tunnel and move to the next transport in the ladder rather than handing the human a broken link.
- **Safety & lifecycle:** keep mockups strictly synthetic (never include real user data, tokens, or secrets, especially over a temporary public tunnel), iterate until the human approves the design, and **stop both the tunnel and local HTTP server** as soon as review finishes.

## 4. Record Approved Artifacts & Real-Component Previews

- Record all approved mockup file paths in the spec (alongside the structured userflows from `skills/userflow-spec.md`) so builders and reviewers share the exact visual target.
- If the human wants a live preview route, sandbox page, or story built from real product components, **make that the first implementation task** in the task graph rather than editing product code during brainstorming.
