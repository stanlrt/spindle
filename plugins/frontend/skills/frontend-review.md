# Frontend Build, Style & Enclosing Lifecycle Review Contract

Review frontend changes across two dimensions that diff-only reading routinely misses: compile-time build/style integrity and enclosing component/reactivity lifecycles.

## 1. Compile-Time Style, Asset & Bundle Gates

Failures in stylesheets, design tokens, icons, and bundle boundaries must be caught at build time in landing gates — never discovered in production.

- **Style compilation:** ensure modified stylesheets/preprocessors compile cleanly under the repository's production build (catching invalid imports, unknown mixins/functions, undefined CSS variables/tokens where checked, and syntax errors).
- **Asset & icon resolution:** verify referenced icons, fonts, images, and static modules resolve cleanly through the bundler rather than relying on fragile unverified string paths.
- **Bundle & dependency hygiene:** watch for accidental server-only imports in client bundles, giant un-split dependencies pulled into the initial chunk, or circular module imports.
- **Negative-control validity:** confirm the repository's style/build gate actually processes the changed directory (if a new stylesheet or entry point is added, ensure it is reachable by the build gate and fails if broken).

## 2. Enclosing Lifecycle, Remount & Reactivity Review

Never review a stateful or reactive diff hunk in isolation. Always open and read the **unchanged enclosing component, hook, store, or module** surrounding the edit:

- **Lifecycle & cleanup:** every event listener, timer, animation frame, observer, WebSocket, or subscription created in an effect/mount hook must have matching teardown on unmount and before re-execution.
- **Async race conditions:** in-flight requests triggered by reactive inputs (search, route params, tabs) must cancel via abort signal or ignore stale responses so an older slow response cannot overwrite newer state.
- **Dependency & reactivity completeness:** verify reactive dependency lists / tracked signals include every read value without causing infinite update loops or capturing stale closures.
- **Keyed lists & remount boundaries:** check stable keys on dynamic lists and confirm whether changing a key or conditional wrapper intentionally resets child state or accidentally wipes user input/scroll/focus.
- **Single source of truth:** flag duplicated state mirrored from props/store into local state via effects; prefer derived computation unless an explicit draft/edit buffer is required.
- **Hydration & environment safety (where applicable):** verify browser-only globals (`window`, `document`, storage, media queries) are guarded from server/pre-render execution and do not produce hydration mismatches.
