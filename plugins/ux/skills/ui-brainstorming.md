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

## 3. Preview, Review & Iterate

- When the repository configures a `browser` capability tool (under `[capabilities]` in `.spindle.toml`), open and inspect or screenshot the mockup files in the real browser to verify layout, spacing, contrast, and interactive states before presenting them.
- Link the mockup file paths clearly for human review.
- Iterate on the mockup files until the human approves the design.

## 4. Record Approved Artifacts & Real-Component Previews

- Record all approved mockup file paths in the spec (alongside the structured userflows from `skills/userflow-spec.md`) so builders and reviewers share the exact visual target.
- If the human wants a live preview route, sandbox page, or story built from real product components, **make that the first implementation task** in the task graph rather than editing product code during brainstorming.
