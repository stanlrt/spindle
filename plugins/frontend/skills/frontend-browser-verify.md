# Real-Browser Verification Contract

Verify every user-visible frontend change against the real rendered application in an actual browser engine using the repository's configured `browser` capability tool (for example, `chrome-devtools-axi`, browser DevTools automation, or Playwright).

## Hard Rule: No Simulated-DOM Substitution

Unit tests and synthetic DOM runners (such as jsdom or happy-dom) are valuable for pure logic, state reducers, and fast regressions, but they **do not** run a real CSS layout engine, font rasterizer, stacking-context compositor, asset loader, or browser network/CSP stack.

- **Never** claim "verified in the real app" or "layout verified" based on unit tests or synthetic DOM snapshots alone.
- If the `browser` capability is unbound or the app cannot be booted in the current environment, builders state that explicitly in `report.toml`'s `not_done` (and reviewers in `review.toml`'s `not_checked`) rather than substituting unit-test output.

## Shared-Session Protocol

When both `ux` and `frontend` checks match a task, launch **one shared browser session** and collect both userflow evidence and technical browser diagnostics in the same pass:

1. **Confirm live target:** verify the browser is pointing at the candidate build/server (not a stale cached bundle or different checkout).
2. **Rendered DOM & semantics:** confirm the expected interactive elements, headings, labels, and states actually mount and update on interaction.
3. **Computed layout across viewports:** test at least one desktop width (e.g. ~1280–1440px) and one narrow mobile width (e.g. ~375–390px):
   - verify no unintended horizontal overflow (`scrollWidth <= clientWidth`),
   - verify no clipped buttons, truncated primary labels without access, overlapping text, or z-index/scroll-container traps.
4. **Console & runtime health:** inspect the browser console throughout every interaction and confirm zero uncaught exceptions, zero unhandled promise rejections, and zero unexpected framework warnings.
5. **Network & asset integrity:** inspect network requests and confirm zero unexpected 4xx/5xx responses, failed API calls, broken images, missing icons, or missing font/stylesheet loads.
6. **Visual evidence:** capture screenshots of key states (and desktop + narrow viewports) and compare them directly against approved designs or visual acceptance criteria.
7. **Record machine-verified receipt:** after committing your final changes on the clean worktree, run:
   ```sh
   spindle gate evidence --capability browser --url <url> --console-errors 0 --network-errors 0 --screenshot <path>
   ```
   (repeat `--screenshot` for each captured state/viewport). If the app cannot be booted in this environment, record the reason in `report.toml`'s `not_done` field instead of fabricating evidence.

## Negative-Control Sanity Check

Confirm your verification actually observes the real page — for instance, verify that an element or text introduced by the candidate commit is present in the live DOM, and that console/network capture is attached *before* navigating so startup errors are never missed.
