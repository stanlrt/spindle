# Structured Userflow Specification & Review Protocol

Define every user-facing journey as a structured, testable Userflow before implementation, and walk every declared flow live in the bound `browser` capability tool during review.

## Required Userflow Fields

Every userflow MUST specify:

- `id`: stable kebab-case identifier (for example, `create-project-from-empty-state`).
- `actor`: who performs the journey (role, permission level, or device context).
- `entry_point`: exact starting route, surface, or trigger.
- `preconditions`: data, auth, or state required before step 1 begins.
- `steps`: ordered list of interactions, each with:
  - `intent`: what the actor is trying to accomplish,
  - `action`: concrete user input (click, type, keyboard shortcut, submit),
  - `system_response`: immediate observable UI/network response,
  - `expected_state`: durable post-step UI and persisted state.
- `error_and_recovery_branches`: concrete failure paths (validation error, network timeout, permission denial, empty result) and how the actor recovers without losing work.
- `negative_control`: at least one concrete counterexample (a broken step, missing feedback, disabled recovery, or broken state transition) proving the walkthrough or automated flow check actually detects failure.

## Standard Templates

### TOML Format

```toml
[[userflows]]
id = "submit-settings-change"
actor = "authenticated editor"
entry_point = "/settings/general"
preconditions = [
  "User is signed in with edit permission",
  "Initial settings have loaded cleanly",
]

[[userflows.steps]]
intent = "Update the display name"
action = "Focus the display name input, clear it, type a valid name, and activate Save"
system_response = "Save button enters pending state and disables duplicate submit"
expected_state = "Confirmation message appears, new name persists after page reload"

[[userflows.error_and_recovery_branches]]
trigger = "Submit an empty display name"
expected_behavior = "Inline validation explains the requirement, focus moves to or references the invalid field, no network request is sent"
recovery = "Enter a valid name and submit again; error clears and save succeeds"

[[userflows.error_and_recovery_branches]]
trigger = "Backend returns 503 during save"
expected_behavior = "Actionable error banner appears; entered display name remains in the input"
recovery = "Activate Retry; save succeeds and error banner clears"

[userflows.negative_control]
planted_failure = "Block the save endpoint or omit the confirmation/error banner"
expected_detection = "Walkthrough fails because expected_state or error feedback is never observed"
```

### Markdown Format

```markdown
### Userflow: `submit-settings-change`
- **Actor:** authenticated editor
- **Entry point:** `/settings/general`
- **Preconditions:** signed in with edit permission; initial settings loaded
- **Steps:**
  1. **Intent:** Update display name | **Action:** edit field and activate Save | **System response:** pending button disables double-submit | **Expected state:** confirmation shown and persisted across reload
- **Error & recovery branches:**
  - *Empty name:* inline validation prevents submit; entering valid text clears error and saves.
  - *Server 503:* actionable error preserves input; Retry succeeds.
- **Negative control:** break save response or hide error feedback; walkthrough must fail to observe `expected_state`.
```

## Paired Review-Time Walkthrough Protocol

1. **Open one shared browser session** using the repo-bound `browser` capability tool (reusing the same session for frontend DOM/layout/console checks).
2. **Walk every declared flow end-to-end:** execute every step using realistic user interactions (including keyboard-only navigation where applicable) and verify both `system_response` and `expected_state` (including reload/persistence when relevant).
3. **Exercise error & recovery branches:** trigger at least the declared validation and failure branches and confirm user input is preserved and recovery works.
4. **Check metric validity (`negative_control`):** verify the flow check is not vacuous (assertions target live rendered state, not mocked shortcuts or stale builds).
5. **Report evidence:** cite concrete observed states/screenshots per flow ID. If a flow cannot be walked because the `browser` capability is unbound or the environment cannot boot the app, record it explicitly in `not_checked` and do not mark it verified.
