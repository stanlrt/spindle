# UX Review Contract

Evaluate every user-facing change on perceptual clarity, interaction predictability, state completeness, and accessibility — verified live in the repository's configured `browser` capability tool.

## 1. Perceptual Clarity (Gestalt Principles)

Check how the eye groups and parses the screen at a glance:

- **Proximity:** labels sit closer to their own control/value than to neighboring controls; spacing separates distinct sections cleanly.
- **Similarity:** controls with equivalent roles share consistent visual styling, sizing, and alignment; dissimilar actions look distinct.
- **Common region:** cards, panels, toolbars, and banners enclose cohesive groups without unnecessary nested boxes.
- **Figure-ground:** overlays, dialogs, popovers, and sticky bars separate unmistakably from the underlying canvas via elevation, scrim, or border contrast.
- **Continuity & closure:** aligned baselines, scannable lists/tables, and clean visual rhythm guide the eye from entry point to primary action.

## 2. Affordances, Signifiers & Cognitive Load

- **Clear affordances:** interactive elements visibly signal interactivity (hover, active, focus, disabled cursors/states); static elements do not mimic buttons or links.
- **Visual hierarchy:** one clear primary action per view or dialog; destructive actions are visually distinct and guarded against accidental triggers.
- **Progressive disclosure:** keep defaults clean and hide secondary/advanced controls until requested so cognitive load stays bounded.
- **Immediate feedback:** every user action acknowledges receipt promptly (pressed/pending state, inline validation, toast/status confirmation).

## 3. Explicit UI States

Verify every affected surface across all five states:

1. **Empty:** explains why nothing is shown yet and offers a clear next action.
2. **Loading:** communicates progress without jarring layout shifts or frozen controls.
3. **Error:** explains what failed in plain language, preserves user input, and provides a concrete recovery action (retry, adjust input, go back).
4. **Populated:** handles both sparse and dense/long content (truncation, wrapping, pagination, or scrolling without overlap).
5. **Optimistic / pending:** prevents duplicate submissions and reconciles cleanly if the operation fails.

## 4. Accessibility & Responsive Layout

- **Keyboard-only operation:** every interactive control is reachable via Tab/Shift+Tab and operable via Enter/Space/Escape/arrow keys; dialogs trap focus and restore it on close.
- **Visible focus & semantics:** focus indicators are clearly visible on every focusable element; landmarks, headings, form labels, and ARIA states match actual behavior.
- **Contrast & zoom:** text, icons, and interactive borders maintain readable contrast and survive browser zoom without broken overlap.
- **Responsive widths:** inspect narrow mobile and wide desktop viewports; confirm zero unintended horizontal overflow and zero clipped or unreachable controls.

## 5. Shared-Session Browser Walkthrough

When both UX and frontend checks apply to a change, execute them in **one shared session** of the bound `browser` tool: walk the declared userflows while simultaneously inspecting states, accessibility, responsive layout, console health, and visual clarity. Never report a live check as passing if the browser tool was not actually run; list anything unchecked in `not_checked`.
