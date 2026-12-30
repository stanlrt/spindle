# Repo graph and dispatcher

Status: proposed. PR 1 can be built from this text, and so can PR 2, except the parts that its open trials decide. Later PRs fix only their interfaces, scope and tests.

Evidence marks:

- **[T]** tested in a scratch repository with git 2.43.
- **[D]** stated in the vendor's documentation or source, not tried.
- **[P]** seen once with `claude -p` 2.1.358, which proves nothing about `claude --bg`.
- **[O]** observed in trials with real `claude --bg` sessions of version 2.1.358.
- **[?]** unverified. It needs a trial before code relies on it.

Limits and timeouts are starting values, not measurements. Most studies named here are correlations or single accounts, and few cover small models.

## Goal

Agents forget to ask what is unblocked, forget checks, and lose rules stated in conversation. So spindle becomes the control plane of one repository:

1. A graph of large tasks lives in git.
2. A program outside the agent sessions, `spindle serve`, starts a session for each ready task. It calls no model API.
3. Each task is one whole feature, given to one frontier session with its full spec. Smaller models use the old engine inside it.
4. A task ends when every condition in its "done when" list holds. Each names its judge: a tool, the end reviewer, or a human. Checks that the builder did not write also run at milestones.
5. Success metrics are files in the repository. They can be added at any time and are tested too.
6. A finished task merges by itself, except for types of change that the repository sends to a person.

Principles: refuse bad input at the transition instead of warning later; use explicit state machines; keep the CLI small; depend on no feature of one harness, such as a built-in workflow tool. The core names no language, package manager, test runner or CI vendor. It knows commands, exit codes, one printed number, file globs and patches.

## Architecture

```
 trunk (git)                        spindle serve                    harness sessions
 docs/spindle/tasks/<id>/   ---->   read graph, step charts,  ---->  one per task, each in
 docs/spindle/gates/<name>/         start effects                    its own worktree
 docs/spindle/closed/       <----   build candidate, gates,   <----  claim file: finished
                                    review, land                     or blocked
```

1. **Trunk holds intent and results.** Trunk is the remote's default branch. A task file never stores a status.
2. **Run state has one guarded store**, in `<git common dir>/spindle/`. Every change is one chart step under a short lock. Agent sessions never write it, they leave a claim in their worktree.
3. **Every effect is written down, done, then confirmed.** Each has a lookup that tells after a crash whether it happened. Losing the store costs only work.
4. **One session per task worktree** at any time.
5. **Nothing lands without the proof that the landing backend demands.**

A session that reports "done" or exits with code 0 has only ended its turn.

## Task files

```
docs/spindle/control.toml               settings of the control plane
docs/spindle/tasks/<id>/task.toml       one folder per open task
docs/spindle/tasks/<id>/spec.md         absent: the task is a stub
docs/spindle/tasks/<id>/checks/         the task's own checks (run from PR 4)
docs/spindle/closed/<id>.tsv            one small file per recently closed task
docs/spindle/closed.tsv                 older closing lines, packed by serve (PR 8)
docs/spindle/gates/<name>/gate.toml     one folder per gate (PR 4)
docs/spindle/gates/<name>/plants/       planted violations (PR 4)
```

```toml
title   = "Export reports as CSV"
needs   = ["report-model"]                 # task ids
touches = ["internal/report/**", "cmd/export/**"]
profile = "big"                            # optional

[[accept]]
rule  = "An export read back gives the same rows"
check = "$SPINDLE_CHECKS/roundtrip.sh"     # written with the spec

[[accept]]
rule        = "A user can start the export from the reports page"
check       = "$SPINDLE_CHECKS/from-the-page.sh"
deliverable = true                         # the result is used the way its user would

[[accept]]
rule     = "The columns match the ones in the spec"
question = "Which test proves the column order?"

[[accept]]                                 # PR 9
rule  = "The export dialog looks right"
human = "dialog"                           # the name used by approve and by needs
files = ["design/export/**"]               # optional: this part lands alone
```

The folder name is the id: kebab-case, at most five words and 60 characters, never reused. `gate` is reserved. `needs`, `touches` and `accept` may be missing in a stub. A task with a spec needs `touches` and at least one `accept`. Each `accept` has a `rule` and exactly one judge:

| Judge | Meaning |
|---|---|
| `check` | a command, run from the repository root with this task's `checks/` folder in `SPINDLE_CHECKS`. It binds only this task. An optional `budget` works as for a gate |
| `gate` | a gate that is already on trunk. It binds this task even if it blocks no other |
| `question` | the end reviewer answers it with evidence |
| `human` | a person approves it |

Validation refuses:

- an unknown key, a missing title, an empty text or `spec.md`, a tab or newline in the title, other control characters anywhere;
- a glob that is malformed, leaves the repository, or is written so that it matches nothing, such as `./x` or `a\b\**`. The same rules hold for `paths` in `control.toml`;
- two `accept` entries with the same rule, a `budget` without `check` or not above zero, `files` without `human`;
- in `task add`, a `profile` that `control.toml` does not have;
- a `needs` entry that names no open or closed task, or a cancelled one;
- a cycle;
- an id with a closing line. From PR 9, a last line `reopened`, or `approved` for one of its conditions, is allowed;
- from PR 9, two human conditions of one task with the same name, or whose `files` overlap;
- a spec with a list item under `## Open questions`;
- a spec without exactly one `deliverable` entry.

There are no node types. An audit is a task that gives a report and stub tasks. A sweep has `touches = ["**"]` and so runs alone. A stub is never dispatched, because writing a spec needs the user.

### Checks at milestones

In one study (FeatureArc, ten agents pooled, Opus 5.5 among them), agents missed an earlier failure in 94.9% of the stages after a failed one. That is a correlation, and no study found shows that milestone checks improve the shipped result.

- The session that writes the spec with the user also writes the checks. They reach trunk with the spec. The builder is always another session, perhaps with the same model.
- `task add` runs each check on a clean checkout of trunk. A check that already passes is refused, because it proves nothing about the new work.
- A check uses the interface that the spec fixes: a command, a file, a page. The entries stand in milestone order.
- After a new commit on a builder's branch, `serve` runs trunk's version of the checks on it, in a clean worktree.
- The builder gets the list of milestones that hold, still fail, or held before and broke, unasked, through a hook after its next tool call, which works in Claude Code **[O]** and is open elsewhere **[?]**, or else from the Stop hook and `gate run`.
- Only on the candidate must all checks pass.
- A builder that thinks a check is wrong uses `task block`. Only `task add`, from outside the worktree, can change it.

The checks leave trunk when the task closes. A rule that should outlive the task becomes a gate.

**The real deliverable is used.** In another study (one task, 12 runs with Opus 4.7 and GPT-5.5), 11 runs passed nearly all tests, and 7 left part of the requested library dead or missing. So one `accept` entry per task is marked `deliverable`. It uses the result as its user would, such as by running the installed command, or its judge is a question or a human. The reviewer also always answers: "Where is each requested part reached from the real entry point, and which part is missing or never used?" The builder can read the checks and still game them.

### Human conditions (PR 9)

- The judges come in a fixed order: tools, the end reviewer, the human. The task waits in `merge_ready`. It holds no slot and has no timeout.
- `approve <id>/<name>` accepts a condition. `reply` sends comments and starts the agent again. Both also work while the agent works or another part lands.
- An approval is bound to the content that the human saw. If that content changes, the approval is void.
- A condition with `files` is a **part**. An approved part lands alone and unblocks the tasks that need `"<id>/<name>"`, which receive the approved files as input. Files of no part land with the last one. The end review skips the files of a part.
- After a part lands, `serve` merges trunk into the builder branch, or later changes to that part would conflict **[T]**.
- `task reopen <id>/<name>` withdraws an approval. Running dependents get a message, and their review becomes stale. Closed ones get an upkeep task.
- A brainstorm is a task of its own only when several tasks depend on it or other work can go on without it.

### Closed tasks

The commit that lands a task also makes the **closing edit**: it deletes the folder and writes a closing line to `docs/spindle/closed/<id>.tsv`:

```
2027-01-08	export-csv	done	<task.toml blob>	<spec.md blob>	Export reports as CSV
```

Outcomes are `done` and `cancelled`, and from PR 9 `approved` and `reopened`. For `approved`, the id is `<task>/<name>`. `reopened` writes one line for the condition and one for the task. The last column is the title, for `reopened` the reason. A stub has `-` in place of the spec blob. A cancelled task that had no `task.toml` has `-` in place of the task blob. A spindle that does not know an outcome asks for an update. In a clone with full history, `git show <blob>` still prints the closed spec.

- A task is open when its folder is on trunk. Otherwise the last line for its id decides.
- Each task writes only its own file, so two closings never conflict **[T]**.
- From PR 8, `serve` packs 200 such files into `closed.tsv` in one commit, without a conflict with other closings **[T]**. A line in `closed/` is newer than a packed line.

### Writing to trunk

Agents write a task folder under the ignored `.spindle/drafts/<id>/`. `spindle task add <dir>...` validates it against current trunk, commits it on top of trunk without a checkout, and pushes. If git refuses the push because trunk moved **[T]**, the command fetches, validates again and retries, at most three times. If the server refuses direct pushes, the command pushes a branch, exits with 1 and prints how to open a pull request. Every command that commits to trunk does the same. No such commit, and no closing edit, changes a path that it was not asked to add or remove. Before the push, spindle compares the old tree with the new one, and otherwise refuses with the path and the reason, such as a symlink where it needs a folder. `task add` refuses a folder that already lies under `docs/spindle/tasks/`, because such untracked files make the next `git pull` fail **[T]**.

The same command replaces the files of an open task. In `checking`, `reviewing` or `merge_ready` that discards finished checks, so it demands `--now`. It refuses in `merging`. New stub folders in a builder's branch are allowed and land with its work.

## Graph rules

The graph is computed from trunk on each pass, never stored. Each open task has the first view that fits, with a reason:

| View | Meaning |
|---|---|
| `invalid` | its file breaks a rule, it is in a cycle, or it depends on an invalid task |
| `stub` | no spec |
| `in progress` | has a run record, so it does not start again |
| `waiting` | a need is not closed |
| `held` | ready, but it collides with a task in progress, or with a held one that goes first |
| `ready` | can start when a slot is free |

An invalid file blocks only itself and its dependents. A need on a task is met when it is closed as `done`, a need on a condition when its last line is `approved`.

- **Footprint.** A task in progress covers its `touches`, or everything if they became invalid on trunk, plus the files its branch has changed. A branch without a commit in common with trunk may have changed everything. In `blocked` or `merge_ready`, only the changed files count, so a waiting sweep does not stop the repository. Landed parts leave the footprint. What a glob under `shared` in `control.toml` covers completely, such as a lockfile, is left out.
- **Collision.** Files may not exist yet, so two globs collide when the fixed prefix of one contains that of the other. A glob that begins with a wildcard thus collides with everything. A changed file collides with a glob that matches it. Only starts are held, so nothing deadlocks. `task add --check` prints the collisions of a new task.
- **Order.** Tasks that unblock the most open tasks, also through others, go first, then the lower id. Two ready tasks can collide, so the views are computed again after each start.
- **Reservation.** When the first task in the order is held, later tasks that collide with it may not start, or a sweep would wait forever. This ends when a holder waits for a person.
- **Missed collision.** Globs only order the starts: in one sample, 47% of text conflicts shared no file. After each trunk move, `git merge-tree` checks every open branch. It exits with 1 on a conflict **[T]**. The task that lands second resolves the conflict and passes every check again.

## Task state machine

The chart uses the existing `internal/chart` kernel. In each state, its validation demands a row for every event or an entry in the list of ignored ones. PR 1 adds `Enabled(cfg, event, ctx)`, so that `lifecycle` refuses a user command without an enabled row.

Validation also refuses unreachable states, so PR 1 leaves out `checking`, which PR 4 adds, and `reviewing` and `merging`, which PR 5 adds. A row leaves out the states that do not exist yet. Until PR 4, the next state `checking` means `merge_ready`. New states and fields keep the schema number of a record, or an update would strand running tasks.

### States

| State | Meaning |
|---|---|
| `planned` | waits in the graph, has no run record |
| `starting` | waits for a slot and the harness, then for the hook proof of its session |
| `building` | a session works |
| `checking` | the candidate is built, its gates and checks run |
| `reviewing` | waits for a slot, then the end reviewer works |
| `merge_ready` | the candidate is good and waits for a person, a pull request or a landing lane |
| `merging` | the push may have happened |
| `blocked` | has a reason, and waits for a person or trunk |
| `done`, `cancelled` | final, read from trunk |

**Slots.** `dispatch` takes a slot in the same step that enters `starting`, so a slow setup command counts. The slot is given back on entering any state other than `starting`, `building` and `reviewing`. It is also given back while the task may not start a session, because its harness is stopped or refuses. Tasks that wait in `starting` or `reviewing` get a free slot before new tasks do.

Every state except `planned`, `done` and `cancelled` keeps its footprint. Every wait has a limit, except a wait for a person, a slot, trunk or a stopped harness. `status` names which one it is.

### Claims and hook proofs are read by level

On every pass `serve` compares the newest files with the current state, and never drops one because the state changed first.

- A claim whose nonce or session is not the current one is discarded and logged.
- `serve` repeats the checks of `task finish`. If they pass, the event is `finish_claimed`, otherwise `claim_rejected` with the reason. A block claim gives `block_claimed`.
- In every state, a claim counts only once its session has a valid hook proof for the same nonce. Until then it waits in its file.
- A valid proof marks the messages of its attempt as delivered, in every state. `session_seen` then fires in `starting`, also for a proof that was written while the task was `blocked`.
- In `merging`, a new claim comes too late, and cleanup keeps the worktree.

### Transitions

Rows for one state and event are tried from top to bottom. "Active" stands for `starting`, `building`, `checking`, `reviewing`, `merge_ready` and `blocked`. A row that stays in its state is an `Internal` transition of the kernel, so no entry action runs again. Counts are kept per task. Any `reply` resets them all. An accepted claim resets all but the counts of repeated failures and rounds. An empty PR cell means PR 1.

| State | Event | Guard | Next | Effect | PR |
|---|---|---|---|---|---|
| planned | `dispatch` | ready, slot free, harness may start, preflight passes | starting | take the slot | |
| planned | `branch_found` | | blocked | name the branch, withdraw its candidate. A reply starts a new session in it | |
| starting, reviewing | `launch` | | same | take a slot if none is held; launch or resume | |
| starting | `session_seen` | launched, proof matches this attempt and its session | building | | |
| starting | `worktree_busy` | | blocked | name the session that did not end | |
| starting | `setup_failed` | | blocked | stop the session if it lives, keep the end of the output | |
| starting | `launch_failed` | first | starting | launch again | |
| starting | `launch_failed` | else | blocked | stop the session if it lives | |
| starting, building | `needs_input` | | blocked | keep the session open | |
| active | `finish_claimed`, `block_claimed` | a correction is undelivered | starting | send it | |
| active | `finish_claimed` | else | checking | stop the session and any reviewer, new candidate | |
| active | `block_claimed` | else | blocked | keep the reason or question | |
| active | `claim_rejected` | under 2 nudges | starting | send the reason | |
| active | `claim_rejected` | else | blocked | | |
| building | `idle_without_claim` | under 2 nudges | starting | send a nudge | |
| building | `lease_expired`, `session_lost` | first of its kind | starting | stop the session if it lives, resume it | |
| building | `idle_without_claim`, `lease_expired`, `session_lost` | else | blocked | stop the session if it lives | |
| starting, building | `reply`, `spec_changed` | `--now`, launched | starting | stop the session, send the change | |
| starting, building | `reply` | else | same | queue the text | |
| checking, reviewing, merging | `reply` | a part is landing | same | queue the text | 9 |
| checking, reviewing, merge_ready | `reply` | else | starting | stop gates and reviewer, send the text | |
| blocked | `reply` | no text, no `--fresh`, no undelivered correction; blocked in checking, reviewing, merge_ready or merging, and not by a claim | checking | new candidate | |
| blocked | `reply` | else | starting | send the text, or "go on" | |
| blocked | `input_given` | blocked in starting | starting | wait for its hook proof | |
| blocked | `input_given` | else | building | the user typed in the session | |
| checking | `gates_passed` | review needed, no current one that passed | reviewing | start the reviewer | 5 |
| checking | `gates_passed` | else | merge_ready | | 4 |
| checking | `main_broken` | | blocked | add an upkeep task (PR 8) | 4 |
| checking, reviewing | `gates_failed`, `findings` | a swing between rules | blocked | show the rules and the rounds | 4 |
| checking, reviewing | `gates_failed`, `findings` | no rule at its third failure, under 8 rounds | starting | send the full report | 4 |
| checking, reviewing | `gates_failed`, `findings` | else | blocked | | 4 |
| checking | `gate_error` | first | checking | run again | 4 |
| checking | `gate_error` | else | blocked | | 4 |
| checking | `main_moved` | | checking | new candidate; keep results that still hold | 4 |
| reviewing | `review_passed` | | merge_ready | | 5 |
| reviewing | `reviewer_lost` | first | reviewing | start another | 5 |
| reviewing | `reviewer_lost` | else | blocked | | 5 |
| checking, merge_ready | `conflict` | the profile may not resolve conflicts | blocked | | 5 |
| checking, merge_ready | `conflict` | else | starting | ask to merge trunk, not counted | |
| merge_ready | `gates_changed` | | checking | new candidate | 4 |
| merge_ready | `approve` | | merge_ready | bind the approval to the content | 5 |
| starting, building, checking, reviewing, merging, blocked | `approve` | names a human condition, a claim was accepted | same | bind the approval to the claimed content | 9 |
| merge_ready | completion | allowed, holds a lane, proof and attempt current | merging | hand over to the backend | 5 |
| merge_ready | completion | allowed, holds a lane, else | checking | new candidate | 5 |
| checking, merge_ready | `publish_failed` | no answer from the server, under 8 tries | same | try again after a minute, then after twice the last wait | |
| merging | `publish_failed` | no answer from the server, under 8 tries | merge_ready | the same | 5 |
| checking, merge_ready, merging | `publish_failed` | else | blocked | | |
| merging | `part_on_main` | a correction is undelivered | starting | merge trunk, send the text | 9 |
| merging | `part_on_main` | else | merge_ready | merge trunk into the branch | 9 |
| merging | `main_moved` | not on trunk | checking | new candidate | 5 |
| blocked | `main_moved` | the reason is a broken main, or a swing and one of its gates or questions changed; no undelivered correction | checking | clear the rounds of a swing | 4 |
| blocked | `main_moved` | the same reason, a correction is undelivered | starting | clear the rounds of a swing, send it | 4 |
| blocked | `spec_changed` | blocked by a swing, one of its checks or questions changed | starting | clear the rounds, send the change | 4 |
| starting, building, blocked | `spec_changed` | else | same | queue the change as a message | |
| checking, reviewing, merge_ready | `spec_changed` | | starting | stop gates and reviewer, send the change | |
| starting, building, merge_ready | `folder_gone` | | blocked | stop the session if it lives; put the folder back or cancel | |
| any but done, cancelled | `closed_on_main` | closed as `done` | done | clean up | |
| any but done, cancelled | `closed_on_main` | closed as `cancelled` | cancelled | clean up | |

Every other pair, and every pair whose last row has a guard, stands in a hand-written list of ignored events with reasons. The user events `reply` and `approve` are refused instead, and so is a `reply` without text outside `blocked`. `task cancel` and `task reopen` commit to trunk, and the chart follows trunk.

- Every row that leads to `starting` asks for a new session, stops the old one at once and records what to send. The task then does not count as launched until step 4 of the launch. Until then the previous session gives no event except its claims, but a failure of steps 1 to 3 does. `launch` fires when a slot is held or free and the harness may start. `input_given` is the exception: a session that was already launched has 3 more minutes for its proof, and no second one starts.
- When `Preflight` or `Prepare` refuses a launch, the task waits in its state, at first `planned`. `status` shows the refusal and the fixing command under "waiting on you", and `serve` tries again once a minute. An unknown `profile` is such a refusal, and so is a worktree that git cannot create. So is a folder that is not trusted, also when only `Start` finds it, and never `launch_failed`. A launch that is open when its harness is stopped is taken back.
- `branch_found` replaces `dispatch` when the task's branch or worktree exists without a record. A final record of a task that is open on trunk is dropped, except its undelivered corrections, and the task is `planned` again.
- "Allowed" means that every human condition is approved, those of the merge policy included, every blocking gate that applies has a valid proof, and no wait after a failed try is running. For a part, only its own condition counts. If the backend cannot land in this repository, the user merges.
- "Review needed" means that the candidate changes a file outside the parts, does not qualify for an opt-in surgical fast-path, and the profile has a reviewer. Without one, the human gets the questions with the approval request.
- `gates_changed` means that a blocking gate that applies to the candidate was added or changed on trunk since the candidate was built. `reviewing` ignores it, because `merge_ready` sees it again.
- `input_given` means that a builder session works again after it was seen idle or waiting, not that a turn goes on after its claim. It may exceed the slot limit. The record tells it only for a session that asked a person. If a person wakes a session that used `task block` while `serve` is down, the task stays `blocked` until the session claims, or goes idle and works again.
- `reviewer_lost` covers a reviewer that ends, hangs, asks for input or leaves a question unanswered. Reviewers run in a mode that denies instead of asking.
- `setup_failed` also fires when the setup command runs for more than 30 minutes.
- `publish_failed` also fires when a pull request is closed without a merge, for the backend's outcome `Rejected`, and for a failed withdrawal while the next candidate waits for it. The reason then names the pull request to close by hand. A pull request counts as closed only when two `Lookup` calls at least a minute apart, both started after `Publish` returned, miss it, and a fetch of trunk after the second still shows the task open. The server's list can lag behind. "No answer" means none within 5 minutes. In `merging`, `serve` then reads trunk first.
- `gate_error` covers a gate or a task's own check past its time limit, a gate that says it could not run, and a remote check that did not report in time. A milestone run reports such a check as "could not run", and `task add` refuses it.
- When a task enters `starting` or `blocked`, or gets a new candidate, `serve` **withdraws** the published one: it closes the pull request. A candidate that is published only for a `remote` gate is a draft until `merge_ready`.
- `task cancel` of an open task is refused in `merging`, and while another open task needs the id.
- **Cleanup** withdraws a candidate that is still open, then ends every session in the worktree by step 2 of a launch, its two polls included. If a session does not end, the worktree is not clean, or the branch has commits after the landed claim (for a cancelled task, any commit), it keeps the rest and `status` reports it; `task cancel` on the closed task then runs the cleanup again. The landed claim is read from the message of the commit that closed the task, because the user may merge a candidate just after a later claim was accepted. Without an answer from the server it tries again after a minute. Otherwise it removes the worktree, both branches and, last, the record. The record of a `done` task with an undelivered correction stays: `status` shows the text under "waiting on you" as not part of what landed, until `task cancel`, which then commits nothing, drops it.
- `task reopen` on a closed task puts the folder back on trunk, and the task starts from `planned` with only that condition open. On an open task it acts as a `reply` with the reason.

**Repeated failures.** What counts is the same gate, check or question failing again. The second failure goes to a fresh session, which gets the whole rule and each place where it broke, and must redesign, not patch. The third blocks the task, as do eight rounds.

**Swing.** The record keeps, for each round, which rules failed, passed or were not judged. In a swing, rule A failed; later A passed and B failed; later A failed again and B passed. The task is blocked at once and shows every rule that failed in between. A conflict with a question may end at the third failure instead, because a failed gate stops the review.

### Correcting a running task

A correction touches no other task.

- `task reply <id> "<text>"` sends a message. `task add <dir>` changes the spec or the checks, and the change is the message.
- While the agent works, the message is queued until the agent claims to be finished, before any gate runs.
- A message is undelivered until a session that was started with it has an accepted hook proof. Every launch and resume carries all undelivered messages. Entering `blocked` never drops one, and an accepted claim drops only nudges.
- A fresh session gets the spec and every correction so far.
- `--now` stops the session and resumes it with the text or the changed files. `task add --now` writes this wish with the new blobs into the record before it pushes, and `serve` applies it when trunk has these blobs.

## Dispatcher and recovery

### Pass

`spindle serve` holds `serve.lock`, one per repository. It repeats one pass:

1. Read the open pull requests and then fetch trunk, at most once a minute, and at once after a successful push. In this order, a candidate that was merged between the two is closed on trunk and does not look rejected. No new task starts before the first fetch succeeds.
2. Read tasks, gates, closing lines and `control.toml` from trunk objects.
3. Read claims and hook proofs from the task worktrees. Every 2 seconds.
4. Poll harnesses that have live sessions. Every 15 seconds. A failed poll is not an observation.
5. Turn what changed into events and step the charts across all tasks in phases: `closed_on_main` and `folder_gone` first, then `spec_changed`, then hook proofs and claims, and at last session states, timers and candidates. Then step every chart once without an event, so that completion rows see a free lane or a new policy.
6. Fill free slots, waiting tasks first.
7. Start effects. Each runs beside the loop, so a pass never waits for one. A task has two lines of effects: one for its worktree and sessions, one for its candidate. Before the next effect of a line starts, `serve` ends the running one with its child processes and waits for it. Only a withdrawal is not ended by the next effect. Each run has 5 minutes, and `serve` repeats it every minute, also in `blocked`, until the pull request is closed. While the next candidate waits, the waits of the `publish_failed` row apply instead. The next candidate waits for that, a launch does not.

`serve --once` runs one pass, waits for its effects and exits. Without `serve`, the session-start hook shows ready tasks, those that wait for the user, and that `serve` is not running.

### Store

```
<git common dir>/spindle/
  serve.lock     held for the life of serve
  state.lock     held for one chart step
  tasks/<id>.json
  harness.json   for each harness: the tasks blocked in a row, their reasons and tries, the time of the stop,
                 its refusal. Written before the record of the task
  records/<id>/<attempt>/   raw records, see "Reports"
  claude/        settings files of the sessions of Claude Code, see "PR 2"
  log.jsonl      every event, guard result and effect, written before the record. If the next line of a task has
                 the same step number, or its record a lower one, the step did not happen
```

`task reply` and `task approve` take `state.lock`, step the chart and return the result at once, whether or not `serve` runs. No lock is held during an effect. Every run of an effect has its own number and output folder, and counts only while the record names that run, attempt and intent.

### Attempt, lease and claim number

A launch or a resume does this in order:

1. If a worktree or session already exists for the task, it stops every session in it first (step 2), before any check that can refuse and before setup runs, so no old session ever runs beside setup or survives a refused launch. It then creates what is missing: branch, worktree, and a successful setup run.
2. To stop old sessions, it stops the bound session by its reference, listed or not. Then it lists the sessions in the worktree, stops each one that the harness runs in the background (continuing to stop remaining background sessions even if a terminal session is also found), and waits until all have ended. If an earlier start has no accepted hook proof, two good polls at least 30 seconds apart must show no session. If one does not end within 3 minutes, or a person runs one there in a terminal, the event is `worktree_busy`. If the polls fail that long, it is `launch_failed`.
3. If an unconsumed claim with its hook proof is there, it gives up the start, and the claim is handled first.
4. It re-reads trunk right before writing trunk's version of `task.toml` and `spec.md` to `.spindle/task/` (where the prompt points: the copy on the branch is as old as the branch), checks `Prepare`, and notes the attempt and written blobs in the record (which refuses if trunk changed since). The task now counts as launched, and it writes `.spindle/attempt.json` into the worktree: task, attempt number, harness, role (`builder` or `reviewer`) and a random nonce. In this order, serve knows every attempt that a worktree names. Every launch and every resume gets new ones, which voids a claim without a proof. The session id is empty.
5. It starts the session, records the session id that the harness reports, and writes it into `attempt.json`.

The session-start hook appends its session id and the nonce to `.spindle/seen.jsonl`. A task leaves `starting` only when the proof has the nonce and the id of the session that `serve` started, which reveals hooks that are silently off. If no run can report that id any more, the nonce is enough, and `serve` writes the id into `attempt.json` before it accepts the proof. `attempt.json` is also the role marker, because the environment of a launch or resume does not reach the session reliably: Claude Code gives a session the environment of the command that started its background service, which may have been another launch **[O]**. The adapter therefore puts `Launch.Env` into the settings of the session, which every resume keeps **[O]**, and nothing that changes from launch to launch goes there.

`task finish` and `task block` refuse a session whose id is not in `attempt.json`, and everyone while that field is empty. The adapter knows where a harness gives commands the id. For Claude Code it is `CLAUDE_CODE_SESSION_ID` **[O]**.

**Lease.** Each attempt has a lease that ends 60 minutes after its last renewal. The hook proof, `input_given`, a new commit and, from PR 4, a running `spindle run` job of the worktree renew it. When it has ended, `serve` runs `git status` there, and a changed file that is newer than the last renewal renews it too. The harness's word "working" does not. A session that keeps changing files never expires; `status` shows its age. A harness has 5 minutes to report the session that it starts, and the session then 3 minutes for its hook proof. After either limit the event is `launch_failed`. A start that an end of `serve` interrupted has no such limit and is no failure of the harness. It is repeated three times in a row without a hook proof, because each time may cost a session. After that the task is `blocked`.

**Claim number.** This is the attempt number with its nonce. A candidate carries the number of the claim it was built from. The step to `merging` compares it with the record under `state.lock`, and trunk must have no `done` line for the task.

**Old sessions.** Step 2 prevents two sessions, also when a session lives on under the same id. It does not prevent two writers: an ordinary command that a Claude Code session left in the background runs on after the stop of the session, and can still write **[O]**. Its environment holds the id of the session. So step 2 (and worktree removal in cleanup) must also wait for such commands or end them, before the next session starts or the worktree is removed. On Linux, after stopping non-terminal sessions, spindle scans `/proc/<pid>/environ` using each harness's `SessionID` lookup for processes carrying a stopped or observed session id (excluding self, ancestors, and terminal sessions), waits briefly for them to exit on their own, sends `SIGTERM`, waits a grace period, and sends `SIGKILL` to stragglers; if any matching process still survives (e.g. uninterruptible sleep or `EPERM`), step 2 reports `worktree_busy` and cleanup keeps the worktree. On non-Linux systems, reading another process's environment has no portable unprivileged equivalent, so this check is a no-op. If an old session cannot be stopped, no successor starts, and its claim still counts. From PR 4, a hook also refuses tool calls in a task worktree from a session without a hook proof for the current nonce. What a process that escapes this still writes makes the worktree dirty or is in the judged diff.

### Sessions that stop, hang or hit a limit

- **Waiting for a command.** The Stop hook receives the list of running background work **[O]**, subagents included **[P]**. If the list is not empty, the hook lets the turn end and writes `.spindle/waiting.json`, else it removes that file. While it exists, `idle_without_claim` does not fire, but the lease applies.
- **Forgotten claim.** Otherwise the Stop hook refuses to end a builder's turn without a claim, and lists both commands. If the turn ends anyway, `serve` sends up to two nudges. A session that waits for its next message is still live, and a resume would start a copy of it **[O]**, so a nudge stops the session first.
- **Usage limit or outage.** No harness has a verified signal **[?]**. A **harness event** is `launch_failed`, `session_lost`, `lease_expired`, `idle_without_claim`, `reviewer_lost`, or a `needs_input` that names no prompt, as with an expired login. It counts and blocks as its row says.
- **Stop.** When such events blocked two open tasks on one harness, with no commit and no valid claim in between from a session that started after the first block, the harness is **stopped**. `serve` starts and resumes nothing on it, while running sessions go on. `status` shows it under "waiting on you" with the reason of each of these tasks. A task that such an event blocks during the stop joins them.
- **End.** A `reply` to one of these tasks is a try: this task may start sessions until such an event blocks it again. A commit or valid claim of a session that started after the stop ends it, and so does the closing of all these tasks. Until PR 2 nothing goes on by itself: each blocked task needs its own reply, and two bad tasks hold back the good ones.

### Crash recovery

Trunk is trusted first, then the harness, then the store.

| Interrupted effect | Lookup after restart | Then |
|---|---|---|
| create branch and worktree | `git worktree list --porcelain` | end a git that still runs, then reuse, or create. A worktree locked as `initializing` is incomplete: `git worktree remove -f -f`, then create it again **[T]** |
| setup command | exit code 0 recorded? | end a setup process that still runs, then run it again |
| launch, resume, send | a hook proof with this attempt's nonce | adopt that session, also if it has ended, and write its id into `attempt.json`. Without a proof, launch or send again from step 2, with a note that the text may repeat |
| publish the candidate | fetch trunk directly before every repeated call: is the task still open on trunk? | call `Publish` again, also when the branch and the pull request look right: the text may still be that of the earlier candidate. The call is repeatable |
| withdraw the candidate | is the pull request open, or its branch there? | close it and delete the branch |
| gates, checks, review | complete result for this candidate | accept, else run again |
| landing | is the closing line on trunk? | done, else a new candidate |
| another commit to trunk | its change on trunk | done, else again |
| clean up | | run it again from its first step; a verified worktree is renamed aside atomically before pruning and deletion so an interruption mid-removal never looks like uncommitted work |

**Commands that outlive `serve`.** `git worktree add` and the setup command go on when `serve` is killed **[T]**. Each runs under a small wrapper process that leads a process group of its own, holds a locked file with the number of the group, and closes that descriptor for the command itself so a daemon leaving the group never keeps the lock. While the lock is held, the wrapper process itself lives, so the next `serve` can end the group and never hits a reused number. Windows passes no lock on: there, the setup command may run beside its repetition.

**Load.** Sessions count against `max_tasks`. From PR 4, gates run as jobs, and `serve` starts no session below the memory and disk floor of `admit`.

## Reports

A report is a TOML file with fixed fields. A missing or empty field is refused by name; "None" is valid.

- **Builder**, in `.spindle/report.toml`: `summary`; `[[evidence]]` for each `accept` entry, with its exact `rule` and a `proof`; `interface`, the exact names, signatures or formats that other work can use; `not_done`, what was asked for and is missing, with the reason; from PR 5 an answer to each finding, `fixed` or `rebutted`, with its `rule`, `place` and a reason.
- **Reviewer:** `verdict`, `pass` or `fail`; `coverage` (`"full"` or `"partial"`) and the list of reviewed files; an answer with evidence for each question; the rule, place and reason of each finding; `not_checked`. Any finding means `fail`. Rule and place name a finding. Each answer that does not pass must be in the `questions` list of a finding. An answer counts only for the text that was asked. Spindle refuses `verdict = "pass"` when `coverage` is `"partial"` or any candidate diff file is omitted.

`serve` adds links to the raw records: the session transcript if there is one, the full output of each gate, and the reviewer's report. A link without a target is refused. Raw records may hold private data, so they stay in `records/` on this machine, also after cleanup. From PR 8 they are deleted after 90 days.

The builder's report becomes the message of the landing commit. `interface` goes to every task that needs this one. The skill tells the user's session to demand these fields from its subagents, and to check raw records before a claim changes a design.

## Executor interface

```go
package executor

type Executor interface {
    // Prepare returns the launch, or an error that refuses the dispatch.
    Prepare(Assignment) (session.Launch, error)
    // MayFinish says why a finish claim is not valid yet, or nil.
    MayFinish(Assignment) error
}

package session

type Harness interface {
    Preflight(ctx context.Context, dir string) error // version, trust, permission, commit
    Start(ctx context.Context, l Launch) (Ref, error) // a setup fault is its own error type
    Find(ctx context.Context, dir string) ([]Ref, error) // every live session in dir that the harness knows
    Observe(ctx context.Context, refs []Ref) (map[Ref]Observation, error)
    Send(ctx context.Context, r Ref, text string) (Ref, error) // only for a session that has ended; may return a new id
    Stop(ctx context.Context, r Ref) error // returns when it has ended; nil if unknown; ErrInTerminal if a terminal or a script runs it
    OpenCommand(r Ref) string // printed for the user
    SessionID(getenv func(string) string) string // of the session that runs a command
    DecodeHook(event string, payload []byte) (HookInput, error) // session id, source, folder, background work
}
```

`Assignment` holds the task, worktree, branch, trunk and base commit, the attempt, the inputs (interfaces and approved files of what it needs) and the messages. `Launch` holds name, folder, prompt, model, permission mode and environment. Model, permission mode and the harness's command limit are settings of the executor. The dispatcher writes the text for `Send`. `Ref` is the harness with its session id and the worktree, spelled as the caller gave it. An `Observation` is `Working`, `Idle`, `NeedsInput`, `Ended` or `Missing`, with a detail text. `cmd/spindle` registers each adapter by name, and `attempt.json` tells commands and hooks which one to ask. The caller sets a deadline for each call.

From PR 3, a harness without its own supervisor runs under spindle's job supervisor (`__supervise --plain`, without admission or cost recording), which writes process id, session id, launch settings and event stream under `<git common dir>/spindle/<harness>/<worktree-hash>/` (mode `0700`), outside the agent-writable worktree so a sandboxed session cannot tamper with its own permission mode, environment or job records and `git clean -fdx` cannot drop live session state. `Find` and `Observe` read them there, also after a restart.

- **big** gives the whole spec to one session. It plans, delegates and reviews as it likes. Its own review is no proof.
- **small** starts a session that drives the old engine in the same worktree. `MayFinish` asks whether that run is complete. It is not while a step runs, even one of a dropped plan entry. An accepted failed review is no pass for later edits. The engine reviews after each batch. For JIT sub-splitting, `small` enforces a 1-level maximum sub-split depth, requires a configurable stronger `planner` profile (never hardcoded), and supports escalating high-risk change types to a stronger executor instead of micro-splitting below a minimum useful slice size.

### Profiles

Every choice that depends on a model's strength is a field of a **profile** in `control.toml`. A comment names the model and date behind each value.

| Field | `big` | `small` (PR 11) | PR |
|---|---|---|---|
| `executor`, `harness`, `model`, `permission` | see "Settings" | | 1 |
| `lease` | 60 minutes | to be measured | 1 |
| `vendor` | optional vendor tag (inferred from harness family when omitted), used by cross-vendor review selection | same | 5 |
| `reviewer` | another profile, or empty for a fresh session of the same one | must name a stronger profile. Without one, only tools and a human judge | 5 |
| `merge` | the repository's policy | `ask`, so a human decides. The user can change it | 5 |
| `resolve_conflicts` | true | false: a conflict blocks the task | 5 |
| `nudge_tokens` | 20,000 | 0, which means off | 10 |
| `planner` | unused | configurable stronger profile for 1-level JIT sub-splitting (never hardcoded) | 11 |

The `big` values rest on use with frontier models only. PR 11 measures small and local ones. The limits for nudges, failures, rounds and tries stay constants unless PR 11 finds that they should differ. No policy rule names a model in code; from PR 8, rolling behavioral telemetry lets profiles, ceilings and routing adapt from measured behavior rather than static model labels.

### Harnesses

The tested harnesses are Claude Code, Codex, Antigravity CLI and Copilot CLI. Cursor and OpenCode are best effort.

| Harness | Start | State | Open for the user | A finished command wakes the agent | Five-second rule |
|---|---|---|---|---|---|
| Claude Code | `claude --bg --name` **[O]** | `claude agents --json --all` **[O]** | `claude attach` **[D]** | yes **[O]** | main agent: `CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS=5000` **[O]**, set by `install` and the launcher, PR 2. Subagents: `BASH_DEFAULT_TIMEOUT_MS` and `BASH_MAX_TIMEOUT_MS`, both 5000 **[P]**, PR 10, after a trial of all three together |
| Codex | `codex exec --json` **[D]** | event stream | `codex resume <id>` after the run | no: only at its next model request **[D]** | not applied. The prompt asks for one long wait |
| Antigravity | `agy -p --output-format stream-json` **[D]** | event stream | `agy --conversation <id>` after the run | yes **[D]** | a hook overwrites `WaitMsBeforeAsync` **[?]**, PR 10 |
| Copilot CLI | `copilot -p --session-id` **[D]** | process and hooks | `copilot --resume=<id>` after the run | yes **[D]** | unknown; a candidate argument exists **[?]**, PR 10 |

**Five seconds.** A shell command longer than 5 seconds continues in the background, but only where the harness wakes the agent when it ends. Elsewhere the agent would poll.

By its documentation, Codex's sandbox makes the git directory of a linked worktree read-only. If commits fail there in a trial, `serve` commits when it accepts the claim, and milestone checks run on a snapshot of the worktree.

`doctor` reports a session or harness where the rule is not in force. An unattended Claude Code session stops a command that was moved to the background after 30 minutes: a `--bg` session reports this limit, but no such stop was seen **[O]**. With `claude -p` it is 10 **[P]**. The parity table records that limit until PR 4, when longer work runs under `spindle run`.

**Delegation (PR 10).** The session that talks to the user is an orchestrator. A hook steers it towards subagents and never refuses a read.

- It counts the tokens that the main agent reads for each user message: code, documents, web pages and command output. Specs, task files, reports, spindle output and subagent reports do not count. Neither does Codex's hosted web search, which bypasses hooks, unless its profile switches it off.
- Past `nudge_tokens`, it suggests a subagent with a narrow question, once per user message. Builders, reviewers and small orchestrators get no nudge. The log records how often it fires, and whether the agent then delegates.
- A similar message reminds the orchestrator not to edit product code.

## Metrics and gates

A **metric** is a rule the repository must meet, a **gate** its check. The core lists them, runs what a change needs, proves each gate against a planted violation, and refuses an automatic merge on an unproven one. Linters, test runners and mutation tools stay the repository's choice. A skill teaches how to find and test metrics. A copied template passes the same proof and belongs to the repository.

```toml
rule     = "Core packages never reach the old engine"
source   = "design decision, 2026-12-27"
owner    = "maintainer"
cmd      = "scripts/import-check"
inputs   = ["**/*.go", "go.mod"]
owns     = ["internal/archtest/**"]
versions = "go version"
budget   = "60s"
blocks   = "proposed"
```

| Key | Default | Effect |
|---|---|---|
| `rule`, `source`, `owner` | required | the sentence, where it came from, and whom to ask |
| `cmd` | | run from the repository root. Exit code 0 passes, 75 means "could not run", any other fails |
| `remote` | | in place of `cmd`: the name of a check that another system reports for the candidate's commit |
| `inputs` | required | the paths the rule is about, and everything the check reads. They select the gate, form the key of its result, and define overlap. The task and closing files never count |
| `owns` | empty | files that implement the check |
| `versions`, `env` | empty | a command whose output, and variables whose values, are part of the key |
| `budget` | `"60s"` | expected time. At three times the budget a run ends and counts as `gate_error` |
| `when` | `"edit"` | `"land"`: only at landing and with `gate run --tier full` (or `--all`) |
| `blocks` | `"proposed"` | `"yes"` only after a human approved it; `"no"` after a refusal |
| `question` | | in place of `cmd`: the text for the end reviewer (PR 5) |
| `automate` | false | for `question`: add a task that replaces it with a command (PR 8) |
| `limit`, `better`, `ratchet` | | the command prints a number as its last line. The bound, `"lower"` or `"higher"`, and "no worse than on trunk" (PR 8) |

**Another machine.** `cmd` may send the work to a test rig or a CI system, wait and return the exit code, or 75 when the rig is offline. It gets the commit in `SPINDLE_COMMIT`.

**Plants.** A plant is `plants/<name>.patch`, or a folder `plants/<name>/` with an executable `run` that changes the checkout. The second form suits binary files. On a throwaway clean checkout of trunk with the plant, the gate must fail. A plant that no longer applies, changes no file of the `inputs`, or changes a file of `owns`, is a failed proof: the gate would never run for it, or only its check would break. A file in both lists counts as owned. A `remote` gate is proven on a planted commit that `serve` publishes on a scratch branch **[?]**.

**Proof.** A gate is proven when every plant makes it fail and the unmodified tree makes it pass. Its key is the gate definition, the files of `owns`, its plants, the runner, the `setup` command, the output of `versions` and the values of `env`. Only the standard output of `versions` counts, and it must not be empty. In a proof, a run that a signal ended (also as an exit code from 129 to 159), or whose program could not start (126, 127), says nothing, like a run past its time limit. At landing the same run fails. When the key changes, `serve` proves the gate again. Without a valid proof a gate cannot start to block. If a blocking gate loses its proof, its tasks wait for a person under every merge policy.

### From a stated rule to a blocking check

A rule enters with `spindle gate add <dir>`, at any time. The skills ask for rules, because code cannot detect them, and every end review answers: "Does the spec, or a correction, state a rule that has no gate and no question?"

1. **Rules without a check become review questions.** They need no approval. The reviewer answers only the questions whose `inputs` match the change. A rule that trunk already breaks also enters this way, with `automate = true` if a command is possible.
2. **A check enters as `proposed`.** `gate add` proves it on trunk first and refuses it otherwise. From then on it runs where its `inputs` match, and its result goes to the end reviewer beside its rule. It blocks only a task that names it in `accept`.
3. **A human makes it block** with `spindle task approve gate/<name>`. Only this command writes `blocks = "yes"`; `task finish` refuses a branch that does. `spindle task reply gate/<name> "<reason>"` refuses a proposal, or withdraws a gate that already blocks. The rule stays a question. Both commit to trunk. `gate add` refuses the name of a blocking gate. Other changes to one go through a task, under the type `gates`.

Gates that a builder adds in its branch land as `proposed` and cannot judge its own task.

### Rules that contradict each other

The rule graph is not stored. Its edges are overlaps of the `inputs` of two gates or questions, found like task collisions.

- **It holds together with the others today.** `gate add` runs the new check and every overlapping blocking check on one clean checkout of trunk. All must pass. If no file matches the `inputs` yet, the approval request says so.
- **An agent compares the meaning.** `gate add` prints the overlapping rules and questions, and refuses until `compared.toml` in the gate folder has a verdict for each: `compatible`, `conflict` or `unsure`, with one sentence. Each entry repeats the other `rule`, and a verdict on an older text of it counts as missing. The skill gives this to a fresh subagent, which code cannot verify. A question whose verdict is not `compatible` enters as `proposed` too, and is asked only after approval.
- **The human sees both** in the approval request: rule, source, owner, the share of tracked files that its `inputs` match, proof, run time, each overlapping rule with its verdict, and other proposals that overlap.
- **The approval is checked again,** because two proposals can fail together. `approve` repeats the first step on current trunk, and refuses if an overlapping rule has no verdict or a move of trunk touched the `inputs`.
- **A swing blocks the task.** If the user changes or withdraws one of its rules, the task goes on by itself with cleared counts. Otherwise a reply says which rule wins. Inside one session, `gate run` shows a swing and names `task block`.
- **Measures.** The log also gives the swings, and the failures that changed the gate instead of the code. `status` shows a rising median of the blocking checks per landed task.

**What this cannot detect:** a verdict that is out of date because the own rule of a gate changed that does not block yet; a conflict that shows only with a future change, that the comparing agent misses, or that runs through a file neither rule lists; two rules that push different tasks back and forth. A flaky gate looks like a swing, so the report names gates with two results for one key.

**A check that starts to block while tasks run** counts from its approval on trunk. `gate run` says "merge trunk to run it" if the branch lacks its files. Candidates meet it through `main_moved` and `gates_changed`. If a push came first, `approve` proves the gate again. A failure report says that the rule is newer than the task.

### Running gates

`spindle gate run [--tier edited|affected|full] [--all]` is the single CLI surface for an agent at work (`--all` is shorthand for `--tier full` and conflicts with `--tier edited|affected`). Optional commands under `[gates]` (`edited`, `affected`, `full`) in `control.toml` override or extend selection and receive `SPINDLE_COMMIT`, `SPINDLE_TIER` and `SPINDLE_CHANGED`.

- **`edited` (default):** checks files changed since the last green run in the worktree (recorded under `<git-dir>/spindle/`, falling back to the merge base). Delegates to `[gates].edited` if set; otherwise selects active `when = "edit"` gates whose `inputs` match via git diff, and reports all failures together.
- **`affected`:** delegates transitive dependency tracking to `[gates].affected` (the repository's build graph tool). When unset, falls back cleanly to `edited` selection with a note.
- **`full`:** uncached whole-repo verification — runs all active gates (including `when = "land"`) plus `[gates].full` if set. `full` remains the authority for landing; `edited` and `affected` only accelerate the inner loop and pre-review.

- At landing, `serve` runs the task's checks, the gates whose `inputs` match the change, and those named in `accept`. A `proposed` gate that fails there informs the reviewer and stops nothing.
- A result belongs to the contents of the `inputs`, not to a commit or a pull request, and is reused only for the same key. The key of a result is the key of the proof with the files of the `inputs` in place of the plants. A commit that only adds, cancels or closes tasks keeps all results. If a file of `inputs` or `owns` differs from the commit, or git was told to skip it as in a sparse checkout, the gate does not run. If one changes during the run, nothing is recorded.
- Landing trusts only results that `serve` made in clean checkouts, after `setup`, or the remote check. Agent runs have their own store.
- A landing failure that the agent's last `gate run` did not show is a **local miss**.
- A timed gate has `when = "land"` and runs under a machine-wide lock.

**Broken main.** When a gate fails on a candidate, it also runs on trunk. The task's own `accept` entries are not compared: they should fail there.

- Every failing gate fails on trunk too, and the candidate repairs at least one other red gate: `gates_passed`. So two broken gates can be repaired in turn.
- Every failing gate fails on trunk too, and the candidate repairs none: `main_broken`. The task waits until trunk moves.
- Otherwise: `gates_failed`. The report names only the gates that the candidate broke.

**Upkeep (PR 8).** `serve` commits a normal task folder when a proof fails, the same key both passes and fails, a gate fails on trunk, or a reopened human condition was approved again and a closed task used it. The id is `upkeep-<gate or subject>-<short trunk commit>`, with at most one open task per trigger. If the trigger disappears, `serve` cancels the task. The task that repairs trunk goes first and is never held. Before PR 8, `status` lists these cases.

**Any stack.** One test suite runs on three small sample repositories under `testdata/`: a compiled program, a scripted package with another test runner, and something other than software, such as a circuit board with a binary drawing and a rule checker. Only their `control.toml`, tasks and gates differ.

## Review and merge

1. **Candidate.** `git merge-tree --write-tree` joins current trunk and the claimed commit. A temporary index applies the closing edit. `git commit-tree` makes one commit on top of trunk. No checkout is touched **[T]**.
2. **Gates and checks** run on that commit in a clean detached worktree. For `remote` gates, `serve` publishes the candidate and waits for the named checks, at most `remote_timeout`.
3. **End review.** One fresh, read-only session, on the profile that `reviewer` names, runs in the candidate's clean worktree with its own `attempt.json`. It judges against the requirements, with the spec, the corrections, the diff, the results, the questions, and a list of deleted tests, new skips and removed assertions if a command of the repository prints one.
4. **Findings.** The builder fixes or rebuts each one, minor ones included. The same reviewer then checks the answers and the new changes. After a repeated failure the review covers the whole change.

**Review key.** The key of a review is the raw diff without the closing edit: for each changed path, the mode and the blob before and after. It stays the same when trunk changes other files, and it changes when trunk touches a file of the patch **[T]**. `git patch-id` ignores whitespace **[T]**, so it is not used. A review is current when it passed, its key matches the candidate, the task and its spec are unchanged, it answered every question that matches now, and no correction came after it. A new question is answered alone. An approval is bound to the same key. A later correction voids the approval of the whole task, but not of other parts.

**Cross-vendor review (policy-as-config).** `[review]` in `control.toml` sets `cross_vendor = "prefer" | "require" | "off"` (default `"prefer"`), matching profiles by `vendor` (or inferred harness family) with no hardcoded model names or static tiers. When `"prefer"` or `"require"`, `serve` picks a reviewer profile with `reviewer.vendor != builder.vendor` when available. Under `"prefer"`, if only one vendor is configured, it runs same-vendor and notes that in `status` and the pull request; under `"require"`, it blocks with a clear reason. Sensitive `[types.<name>]` policies may optionally require dual-vendor review.

**Diff coverage and sharded review.** `[review] shard_lines` sets a configurable hand-written diff line ceiling (overridable per profile or repository). Diffs above the ceiling split into disjoint file or module shards reviewed independently before aggregating. Every reviewer report records `coverage` (`"full"` or `"partial"`) and the reviewed files against the candidate diff; spindle refuses `verdict = "pass"` on partial coverage or omitted diff files and forces sharding or re-review instead.

### Merge policy by type of change (PR 5)

A **type** is a name, a sentence and a list of globs in `control.toml`. Four types are built in, each with a sentence and `merge = "ask"`: `login`, `payments`, `migrations` and `gates`. Only for `gates` does the core know files by itself.

```toml
merge = "by-type"        # "auto": everything merges by itself. "ask": everything waits

[types.login]
means = "Sign-in, sessions, permissions and secrets"
paths = ["internal/auth/**"]
merge = "ask"

[types.payments]
means = "Prices, charges, refunds and invoices"
paths = []               # this repository has none
merge = "ask"

[types.migrations]
means = "Changes to stored data or its format"
merge = "ask"            # no paths: only the reviewer recognises it

[types.gates]
paths = ["ci/**"]        # added to the files that the core knows
merge = "ask"
```

**Reading the file**

- A table for a built-in type replaces only the keys that it names. A built-in type cannot be removed, only opened with `merge = "auto"`. The reviewer is asked about it either way.
- The user adds a type with a table of its own. Its name is kebab-case, and it needs `means` and `merge`. `paths` may be missing.
- `means` is one line of text. That of `gates` is "Changes to an existing gate, or to what decides whether a change may merge. A new proposed gate is not one".
- Keys count only in lower case. `Merge` is refused, not ignored, because the user would believe that it holds. All problems of the two keys are reported together, and one problem makes the file invalid.

**Recognition**

- **By path.** A changed file that matches a glob gives the change that type. The setup skill proposes the globs, the user confirms.
- **By the reviewer.** The end reviewer gets each `means` sentence and answers whether the change belongs to that type although no path matched. "Yes", "unsure" and a missing answer, as when the type was added or its sentence changed after the review, add the type; the review itself stays current. The reviewer never removes one.
- If the list of changed files is empty, or the files of the gates could not be read, the change waits under every policy. A candidate always holds the closing edit, so an empty list is a fault.
- The policy is read from trunk on each pass: a branch cannot loosen it, and a new one frees a waiting task.

**Defaults.** `login`, `payments`, `migrations` and `gates` ask. Every other change merges by itself once gates and review passed. A type without a `paths` line makes a change wait only by the reviewer's answer. `status` and `doctor` warn about the missing line, except for `gates`, whose files are known without it. An empty list ends the warning.

**Open from the start.** `merge = "auto"`, for one type or for all, can be set on the first day. Three things still wait: a human condition that a task names, a profile that says `ask`, and a task with an unproven blocking gate.

**Tiny surgical fast-path (opt-in).** Off by default. A repository may opt in through `control.toml` policy to skip end LLM review for tiny, low-risk changes that stay within a configured line limit (`<= N` lines), include a regression test, pass full uncached gates, and touch no sensitive change type or path.

If one matching type says `ask`, the change gets a human condition named by the bare id. `status` shows the types and the files that matched. The log records them for each landing, and who or what allowed it.

**The type `gates`** covers `control.toml`, every existing gate folder, the `owns` files of every gate on trunk, the hook settings that a harness adapter names, and the globs of the type. A new `proposed` gate is not part of it. The candidate must pass its own version of a changed gate. Trunk's version also runs, and the approval request shows both results. A changed blocking gate is compared with its overlapping rules again.

### Landing

**Lanes.** The backend says how many tasks may be landing at once. Allowed tasks take a free lane in order of arrival. A task keeps its lane only in `merge_ready` while it is allowed, in `checking` and in `merging`. Otherwise the lane is free at once. So two finished tasks cannot restart each other's gates forever.

```go
package land

type Outcome int // Pending, Landed, Moved, Rejected

type Backend interface {
    // Lanes is how many tasks may be landing at once.
    Lanes() int
    // Base is the commit that new tasks and candidates start from.
    Base(ctx context.Context) (string, error)
    // Current says whether this proof is enough to land on that base.
    Current(p Proof, base string) bool
    // Submit may be repeated for the same candidate.
    Submit(ctx context.Context, c Candidate) error
    Lookup(ctx context.Context, c Candidate) (Outcome, string, error)
}
```

The core assumes no pull request, no gate run for each merge, and no trunk that is always green. Of three public designs, only the first is built: check every change on the trunk it lands on. A backend that skips the re-check when nothing relevant landed accepts an older base in `Current`. One that lands first and checks later returns the last verified commit as `Base`; a failure confirmed by a second run becomes an upkeep task that names the landed commit.

The first backend:

- `Submit` runs `git push <remote> <candidate>:<trunk>`, without force. If trunk moved, git refuses the push **[T]** and the outcome is `Moved`.
- If the server refuses direct pushes, `serve` merges through a pull request, but only if the server demands an up-to-date branch. Otherwise the merged tree may differ from the checked one, so the user merges. `doctor` names the setting.
- It has one lane, so it lands one task per run of the landing gates: 6 per hour with a suite of 10 minutes. The target of one per minute or more needs another backend or faster gates.
- `land.Backend` and `dispatch` avoid single-branch-only assumptions so a future batched-landing backend (landing 2–4 disjoint accepted branches behind one full verification run with automatic bisection on red) and custom git backends plug in cleanly in PR 8+ without changing the core state machine.

## Plugins (PR 12)

A plugin is a versioned folder with `plugin.toml` and commands that exchange JSON. When changed paths match, it may add spec sections, gate templates with plants, review questions, skills, and a language adapter for affected targets, mutants and measures. It cannot add states, write the store or land. The first two are **UX** and **CI design**, which holds everything that knows a language or CI vendor. When measured `full` gate runtime exceeds a configured threshold (for example, 60 seconds) and no fast tier (`edited` or `affected`) is configured in `[gates]`, **CI design** proposes a DAG task to add them, respecting human gating on any new blocking check.

## CLI

| Command | Used by | PR |
|---|---|---|
| `spindle serve [--once] [--max-tasks N]` | user | 1 |
| `spindle status [<id>]` | all | 1, extended |
| `spindle task add [--check] [--now] <dir>...` | orchestrator | 1 |
| `spindle task finish --report <file>` | builder, reviewer | 1 |
| `spindle task block "<reason or question>"` | builder | 1 |
| `spindle task reply <id> ["<text>"] [--fresh] [--now]`, `gate/<name>` | user | 1, 4 for gates |
| `spindle task cancel <id>` | user | 1 |
| `spindle task approve <id>[/<name>]`, `gate/<name>` | user | 4 for gates, 5, `/<name>` in 9 |
| `spindle task reopen <id>/<name> "<reason>"` | user | 9 |
| `spindle gate run [--tier edited\|affected\|full] [--all]` | builder | 4 |
| `spindle gate add <dir>` | orchestrator, builder | 4 |
| `spindle hook <event>` | hooks only, hidden from usage | 1 |

- `add`, `reply`, `cancel`, `approve` and `reopen` are refused inside a task worktree, because a builder could weaken its own spec. From PR 4, a hook before each tool call refuses them to every builder and reviewer, whatever the folder. Any other agent may run `approve`, or `reply` on a gate, only when the user's last message names its subject. Otherwise the hook prints the command for the user. The log records which session approved.
- `--fresh` starts a new session in the same worktree. While a session works, it needs `--now`.
- `status` orders its "waiting on you" list by the tasks that each entry unblocks, and prints the command that opens the session.
- The old commands stay. `spindle check` is still the old engine's Stop check. PR 11 moves the old engine's commands under `spindle small`.

Exit codes: 0 success, 1 failure, 2 wrong usage or refusal. Every refusal prints the state, the failed guard, and each valid command with its arguments. Check and list read one table in `lifecycle`: command, states, guard, arguments, and who may run it. A test compares its `reply` and `approve` entries with the chart. No command answers "what is next".

```
refused: export-csv is merging; reply is not possible now
valid now:
  spindle status export-csv
```

## Package layout

- **PR 1:** `atomicfile` (atomic writes, moved out of `state`, which keeps two thin wrappers); `markdown` (open questions, moved out of `plan`); `archtest` (import test); `trunk` (trunk objects, commits, candidates and pushes); `task` (files, graph and reports); `lifecycle` (chart, commands, record and store); `session` (the harness interface and the fake); `executor` and `executor/big`; `dispatch` (pass, effects, claims, hooks); `land` (publishing a candidate).
- **Later:** `session/claude` (PR 2) and `session/codex` (PR 3), registered by `cmd/spindle`, never imported by `session`; `gate` (PR 4); `mergepolicy` (types of change, and whether a change waits; it does no I/O) and, in `land`, review and backend (PR 5); `executor/small` (PR 11).

Core packages must not reach `engine`, `graph`, `state`, `plan` or `config`, even indirectly; `archtest` checks `go list -deps`, without test files. The old engine may import `atomicfile` and `markdown`. Only `cmd/spindle` and `executor/small` may reach both sides.

**The old engine** becomes the `small` executor:

- **Keep** planning, batches, plan adoption, handling of uncommitted work, `next` and `done`.
- **Extract** `jobs` and `admit` without `config` and `state`, with an options value instead of global hooks (PR 3, or 4 if that comes first); gate selection from `graph/gatecmd.go` and `gitx` (PR 4); the review package without its plan brief and `config` (PR 5).
- **Simplify** in PR 11: review per batch instead of per leaf; no `engine` import in the harness registry; the gate step calls `spindle gate run`. If evidence supports it, a task's work is committed or discarded before its plan entry changes.
- **Delete** in PR 11: the final review, gate and finish stages; `graph.Recover`, schema 1 reading and old config keys, once no such run exists. Each deleted rule must first exist as a tested guard in the core.

Until PR 11, its behaviour tests, golden files and stall fixtures pass unchanged, except those of the hook that PR 10 replaces. A test that pins a list, such as hook entries, may only grow, and the pull request names it. The parked `bench` package stays.

## Spindle's own success metrics

These rules stay in force, each with a planted violation:

- `scripts/check.sh` passes: code is formatted, vetted and exhaustive, and tests pass (PR 0).
- The old engine keeps its rules: fuzz over a fixed seed set, which grows with each triaged nightly failure (PR 0).
- Every feature works on every tested harness, or the parity table justifies the gap (PR 0).
- The core never reaches the old engine, every state handles every event, and every refusal lists the valid commands (PR 1).
- In any order of events, every task ends, or names whom it waits for and accepts the event that ends the wait: a property test with fixed seeds (PR 1).
- A pass without changes starts at most 6 git processes, for any number of tasks (PR 1).
- The log shows the run time of `gate run`, the local miss rate and the blocking checks per landed task (PR 4).
- Closed records and run logs record rolling behavioral telemetry per task and attempt (diff lines, wall time, compaction count when exposed, cross-vendor vs same-vendor first-pass review rate, diff coverage, and post-land fix or revert follow-ups) so routing and sizing never depend on static model labels (PR 8).
- New code fits the architecture: a review question (PR 5). The number of commands grows only with approval (PR 8).
- The nudge leads to delegation (PR 10). The small executor completes a share of a fixed set (PR 11).

**Parity table.** `docs/spindle/parity.toml` has one cell per feature and harness. `native` and `spindle` name the live test that proves the cell on the real CLI. `gap` needs a reason, a source, the harness version and the date of the check. `unknown` means unproven, never absent, and covers what only documentation says. No PR adds a feature without its row. Every pull request checks the structure, and the nightly run checks the age. From PR 8 an outdated cell or a new harness version opens an upkeep task.

## PR plan

The user has approved live trials on Claude Code. Those with `--bg`, which PR 2 needs, have run in a scratch repository that the user trusts. "PR 2" lists what is still open. Consent is still **needed** for live trials of Codex (PR 3), Antigravity and Copilot CLI (PR 10), and the small model and its harness (PR 11). PR 6 runs on Claude Code only, after a cost estimate.

If consent for Codex is missing when PR 2 is done, PR 4 starts and PR 3 waits, its parity cells `unknown`.

### PR 0: guard rails

- Commit a root `spindle.toml` with the repository's gates, and the scoped check as a script under `scripts/`. No machine paths.
- Class each group of the current nightly fuzz failures as an engine fault, a test fault or a known limit. Fix test faults, and engine faults in the parts that stay. A fault in a stage that PR 11 deletes enters `known-failing.txt` with its cause.
- Turn the cause of "final review not current" into a test case for PR 5.
- Add `parity.toml`, its structure test and the nightly age check.

**Done when:** a fresh clone runs its gates without local files; every current fuzz group has a written cause and a fix or a listed entry; all recorded failing seeds and 200 new fixed ones show no unlisted failure; a planted bad parity cell fails the test.

### PR 1: graph and dispatcher with a fake harness

**Result.** The user adds tasks and starts `serve`. Sessions of the fake harness start by themselves. A finished task becomes a pull request with the closing edit. The user merges it, and the next task starts. Only the test binary, which also plays `serve`, registers the fake. The released `serve` refuses a harness without an adapter, in PR 1 every one.

**Not in PR 1:** a real harness, gates, checks, end review, automatic merge, going on after an outage. `task add` refuses `human` entries and needs of the form `<task>/<condition>` by name. `check`, `gate` and `question` entries are validated in form only and printed in the pull request.

**Settings**, `docs/spindle/control.toml`, read from trunk. Without the file, the values shown here apply. A file that names a harness or executor which this binary does not have is invalid too. `serve` does not start with an invalid file. If it becomes invalid later, `serve` keeps the last valid version and starts no new task, and `status` shows the error under "waiting on you".

```toml
max_tasks = 2
shared    = ["go.sum"]
setup     = ""              # command run in a new worktree, such as an install step
worktrees = ""              # default: ../<repo>.spindle/ beside the main checkout
profile   = "big"

[profiles.big]
executor   = "big"
harness    = "claude-code"
model      = ""             # the harness's default
permission = "auto"
lease      = "60m"
```

PR 4 adds `remote_timeout = "60m"` and optional `[gates]` (`edited`, `affected`, `full`) tier commands; PR 5 adds `merge`, `types`, `[review]` (`cross_vendor`, `shard_lines`), and optional surgical fast-path policy settings.

`auto` may stop and wait for a person, and then the task is `blocked` with the command that opens the session. `bypassPermissions` avoids that, but is documented for isolated environments only, so a user must choose it. Sessions need no right to push.

`workspace.Ensure` makes git ignore `.spindle/` in every new worktree. Worktrees sit outside the main checkout, or a harness would load instruction files of parent folders twice.

`serve` and `task add` refuse a git older than 2.41, the first one that knows `GIT_ATTR_SOURCE` **[D]**. They refuse a repository without a remote and print how to add one. A bare local repository is a remote, but until PR 5 a task closes only through a pull request that `gh` can open. If the remote's default branch is unknown, they print `git remote set-head <remote> --auto`.

**Record**, `tasks/<id>.json`: schema, task, state and step number; the reason, and the event and state it was blocked in; the refusal of its last launch; what a cleanup kept; whether it holds a slot; attempt, nonce, when it was launched, end of the lease and of the wait for a proof, whether the proof was accepted, and bound session; branch, worktree, and the exit code and process group of the setup command; the blobs of the task, spec and checks that the agent was told about; the last commit seen; the accepted commit and the last claim consumed; the candidate with its base, its attempt and the reference that `land` returned; counts of launches, nudges, losses, leases and publishing tries; whether the next launch resumes or starts afresh, and the session to resume, until the next hook proof; the wish for `--now` with its blobs; every correction since the task started, with its time and whether it was delivered; other undelivered messages; the effects in progress. PR 4 adds the rounds with the result of each rule, PR 5 the approvals and the review with its key. An unknown schema, state or field is refused with the way out: finish on the old binary, or `task reply --fresh`. That keeps a copy of the old record, which `status` lists and only a person deletes.

**Claim**, `.spindle/claim.json` in the worktree, written by `task finish` and `task block`: claim id, nonce, session id, kind, commit, text, report, time. A new claim replaces the old one. Commits after a claim need a new claim.

`task finish` checks these, and `serve` checks them again:

1. The worktree has an `attempt.json`, and the nonce and the session match.
2. HEAD is on the task's branch and the worktree is clean.
3. The branch changes something compared with trunk, or trunk already contains a claim of this task that was accepted earlier.
4. It changes no closing file and no task folder that exists on trunk. New stub folders are allowed.
5. It merges into trunk without a conflict. Otherwise the refusal names the files and the merge command.
6. The task is valid, and the merged tree has no invalid task that trunk does not have.
7. `MayFinish` agrees, and the report has every field.
8. From PR 4: no gate in the branch turns `blocks` to `"yes"`. From PR 5: every finding has an answer.

**Candidate.** Built as in "Review and merge", step 1. The commit message has the title, the id, the builder's commit and the report. `land` publishes it behind a small interface, `Publish`, `Lookup` and `Withdraw`, so the core does not know what a pull request is. The first implementation force-pushes the commit with a lease to `spindle-ready/<id>` and opens a pull request through `gh` if none is open, else it replaces its own part of the title and text; the tests use a fake. `Withdraw` closes the pull request and deletes that branch, so that an interrupted opening cannot succeed late. If a person pushed to that branch, `Publish` and `Withdraw` leave it as it is and name the commit, unless that commit is on trunk; `Withdraw` still closes the pull request. Both find the pull request by that branch. `gh` is told the repository that trunk is fetched from, which must be on github.com. A host name from the user's `ssh` settings that leads there also works. The builder's branch, `spindle/<id>`, stays untouched. An open pull request stays valid until its own files conflict with trunk.

If the user merges the builder's branch by hand, the candidate still merges and then holds only the closing edit **[T]**. `status` asks for that merge.

**Status.** It prints the graph when trunk has tasks, then the old digest if a run is active. `status <id>` prints state, reason, needs, holders, worktree, session, open command, pull request, last events and valid commands.

**Build order**

1. `atomicfile`, `archtest`, and `task` with table tests, no git.
2. A reading of how Gas Town and OpenAI Symphony handle recovery, for the chart.
3. `Enabled` in the kernel.
4. `trunk` and `land`, tested on real scratch repositories.
5. `lifecycle`: chart, command table, store, refusal text, property test. Export the D2 diagram to `docs/diagrams/`.
6. `session` with the contract test that every adapter must pass, and the fake harness, which plays each possible answer to the trials of PR 2; `executor/big`.
7. `dispatch`, the hook commands and the crash test. The tests call `spindle hook` directly; `hooks/run-hook` changes in PR 2.
8. CLI, README, skill text for writing tasks, parity rows.

All limits come from one settings value and one clock, so tests can shorten them.

**Crash test,** with real git. The fake harness can list a new session late, start a copy on resume, fail a poll, refuse every launch, hang during a start, claim before it is listed, claim and end while `serve` is down, and write after it reported its end. The test kills `serve` before and after each effect of PR 1 (create the worktree, setup, launch or resume, stop, publish, withdraw, clean up), and also during the first two. It also closes a task during a start. After each restart it checks: at most one live session per worktree, no accepted claim from another session, no valid claim discarded, no lost commit or correction, at most one open pull request per task, and every task moves on or names its blocker.

**Done when**, on the fake harness and a fake pull request server:

1. A chain of three tasks completes when each pull request is merged, without any other command.
2. The crash test passes. A task whose store was lost, and one that reopens on trunk while its old branch was kept, end in `blocked` and go on after a reply.
3. Every state and user command either steps or is refused with a list of valid commands. Each row has an id and a test case that reaches it through `Step`; a row without a case fails.
4. Graph: a cycle from two valid branches, during which an unrelated task still finishes; a sweep is not starved; a held sweep whose holder is `blocked` lets later tasks start; a sweep that is itself `blocked` covers only its changed files; damaged `touches` of a running task; a slow setup with more ready tasks than slots; `control.toml` becomes invalid while `serve` runs.
5. Claims: a second commit and claim after the first; a block and a finish in one turn; an answer that leads to a claim between two polls; a claim that became invalid when trunk moved; a turn that ends while a background command runs; a second claim for the same commit after a correction; a session without a hook proof cannot finish a task, also not from `blocked`.
6. Leases: a session that claims after its successor started is refused; one that cannot be stopped blocks the task, and its claim then counts; a session that only says "working" loses its lease, and a commit or a changed file renews it; an answer after the end of the lease does not stop the session; the end of a session that a launch stopped counts as no failure.
7. Corrections: with three running tasks, `reply --now` or `task add --now` on one restarts only that one. A queued correction arrives before the candidate is built, also after a block and a finish in one turn, and after a launch that failed twice. A fresh session gets an earlier, delivered correction. A correction in `merge_ready` closes the pull request, also when the server is away at first or the pull request was just being opened. If the user merges first, `status` keeps the correction.
8. A report with a missing field is refused by name. The `interface` of a finished task is in the prompt of its dependent.
9. Harness: one bad task reaches `blocked` with its own reason and does not stop good ones. A second one in a row stops the harness, also across a restart of `serve`: running sessions finish, no other starts, and `status` names both reasons. A reply starts only its own task. A commit of that session ends the stop, one of an older session does not, and cancelling both tasks does. A refused preflight shows in `status` and counts as no failure.
10. Trunk: two candidates merge one after the other without a rebuild; a builder's branch merged by hand still closes through its pull request, also after a correction; ten minutes without the server block nobody; a withdrawal that fails for good blocks the task and names the pull request.
11. `archtest` catches its planted import. The tests of the old engine pass as "The old engine" demands.

### PR 2: real Claude Code sessions

**Trials.** Answers from `--bg` sessions of version 2.1.358, all **[O]**:

- A new session is listed before the start command returns, with its full id and the worktree's own path. For under a second its row has no `pid`.
- While a command runs after the end of the turn, `status` is `busy` and `state` is `done`. The Stop hook sees the command, and its end wakes the session.
- After a Stop hook has refused the end of a turn with exit code 2, `state` stays `working` until the next resume, also when the session is idle.
- `--settings` and `--permission-mode` hold, also after a resume. Commands, hooks and the list show the same session id.
- A resume goes on under the same id only if the session has ended and the command has no option. Otherwise it starts a copy, prints a note, and exits with 0. The copy of a live session has none of the settings.
- A stop ends the process within half a second, but not a command in the background. `state` then stays `done`, or becomes `stopped`.
- The session outlives a launcher that is killed with its process group.
- The trust of the main checkout covers a linked worktree. The record is in `$CLAUDE_CONFIG_DIR/.claude.json` if that variable is set.
- A hook after a tool call can add text for the agent. `Harness` has no event for it yet.

Still open **[?]**:

- What spindle sees when the login has expired, the network is gone or, once it happens, a usage limit is hit. This needs a separate configuration, never a logout of the user.
- Whether the session id survives automatic compaction and `/clear`. If not, a hook proof with the current nonce whose source is `compact` or `clear` binds the new id.
- Whether the agent can run `task finish` and `task block` in mode `auto` without a question. If not, the launch settings allow exactly these two and `status`.
- How the settings of a launch merge with those of the user and of plugins, and how two Stop hooks act together. The trials left the user's settings out, and the adapter does not.
- Whether a resume still finds settings that were passed inline. The program names a file in the temp folder for them. The trials passed a file of their own, and so does the adapter.
- Whether the three variables of the five-second rule work together in a `--bg` session. The trials set the one for the main agent there, and the two for subagents only with `claude -p`. Until then the launcher sets only the first.
- What a row says between a resume and its process, during `claude respawn`, after an update of Claude Code, and after a crash. A row without `pid` that says `working` was never seen after the first second of a launch.
- What `claude stop` does to a session without a process.
- When a resume prints one of these texts, which were only read in the program: `Previous session is still shutting down`, `Your message is saved and will be delivered when session ...`, `A waiting message hasn't run yet and would be lost`. A trial sends a message right after a stop, with a slow SessionEnd hook. Until then the adapter tries the first refusal again for 10 seconds, and fails on the other two.
- How long a session is `idle` before it reads its first prompt when the user's settings, hooks and plugins are loaded. Without them it was half a second.
- What `--bg` does with a prompt that begins with `/`, `!`, `-` or a space, or that is one word. The adapter puts a plain line in front of every prompt.
- Whether the trust of a parent folder counts. The adapter believes the text of the program: it does, except for the home folder.
- Whether the end of the control group in which `serve` runs, as with a systemd service, ends the background service and its sessions.
- How to pass a prompt over 128 KiB, the limit of Linux for one argument. The adapter refuses one.

**Adapter.** `session/claude` launches, observes, and decodes the hook fields that `HookInput` needs. The existing `harness/claudecode` keeps the hooks and settings of the old engine, and stays outside the core because it reaches `graph`.

- Start: `claude --bg --name <name> --model <model> --permission-mode <mode> --settings <file> "<prompt>"`, with the worktree as working directory. The file lies in `<git common dir>/spindle/claude/` and is named by its content, so every resume finds it. Its `env` carries the variable of the five-second rule for the main agent, which here overrides a value of the user, and `Launch.Env`. The start command prints the short id, and the list gives the full one. `Start` returns when the session has a process. If none appears within 30 seconds, it returns the `Ref` with an error.
- Install: `spindle install` writes the variable of the main agent into the user's settings, names it in its consent line, and keeps an existing value.
- Find: `claude agents --json --all`, filtered by the folder. A session is live when its row has a `pid`, or does not say that it has ended. `name` may be missing, and so are `state` and `id` where `kind` is `interactive` **[P]**. Any other gap in a row is an error of the whole list, and so is a `status` without a `pid`: Claude Code updates itself, and a renamed field must not make a live session look ended.
- Send: only to a session that has ended, `claude --resume <id> --bg "<text>"` without any option. Only the note `woke session <short id>` is a success. After any other output, an error or the end of the context, the adapter waits up to 30 seconds for the session that comes up, a copy or the old one, stops it and fails. A copy may lack the settings, and a resumed session looks ended until it has a process.
- Stop: `claude stop <id>`, up to three times, until the row has ended. Else it is an error. A session without a process gets 30 seconds to start first. For a row that is not `background` it returns `ErrInTerminal`.
- Every command of claude has a minute to answer.
- Preflight: version 2.1.358, the one of the trials, or later, a session list in the known form, and folder trust. It refuses with the fixing command, for the main checkout. `Start` reports `Workspace not trusted` as a setup fault.

`status` decides, not `state`. The first row that fits counts.

| Row in the list | Observation | Event |
|---|---|---|
| no `pid`, `state` is `done`, `stopped`, `blocked` **[O]** or `failed` **[?]** | Ended | `session_lost`, or `launch_failed` in `starting` |
| no `pid`, any other `state`. `working` is normal in the first second **[O]**; later it was not seen **[?]** | Working, with a detail that says so | none: only the limits of the launch and the lease end it |
| `status` is `busy`, also with `state` `done` **[O]** | Working | none; `input_given` if the task was blocked |
| `status` is `waiting`, or `state` is `blocked` **[O]** | NeedsInput. The detail is `waitingFor`: the kind of prompt, not its text. It can be missing | `needs_input` |
| `status` is `idle`, `kind` is not `background` | Working: a terminal or `claude -p` runs it | none |
| `status` is `idle` for 10 seconds, whatever `state` says **[O]**. A new session is idle too until it reads its prompt, so Idle can also mean that it has not begun | Idle | `idle_without_claim`, after 2 minutes without a new claim and without `waiting.json`. A shorter wait could stop a session that starts slowly |
| absent in two good polls. Rare, because ended sessions stay listed **[O]** | Missing | same as Ended |
| any other `status` | Working | none; `status` of spindle shows the unknown value |

The reason of `launch_failed` names `spindle doctor`.

**Hooks.** `hooks/run-hook` passes its payload on in two more modes:

- `session-start`: `spindle hook session-start` runs first. In a task worktree it writes the hook proof, prints a short text for the role in `attempt.json` (the task, its state and the commands that end the turn), and exits with 3. The script then prints nothing else, or `using-spindle` would send a builder to brainstorming. With any other code it prints what it prints today, and with 0 also the output of the command, as "Pass" describes it.
- `stop`: first `spindle check`, unchanged. Then `spindle hook stop`, which in a task worktree, for the bound session, exits with 0 when there is a claim for HEAD with the current nonce or background work runs. Otherwise it exits with 2 and lists `task finish` and `task block`.

**Prompt.** The template holds: the paths of the task and spec; the instruction to build the whole task; the inputs; how to wait for long commands, and their time limit; that a subagent waits for its commands before it answers, because they end with it **[P]**; the two ways to end, and that `task block` is right when two rules cannot both hold or a check is wrong; the report fields; the messages of this attempt.

**Going on after an outage.** From these trials PR 2 designs how blocked tasks go on without a reply, and this file is reviewed again before that is built. A test session left everything stopped when `serve` died during it, and a pause freed two bad tasks again and again. Tries in rounds every 30 minutes started bad tasks without end once no good one was left. The new design must:

- tell an outage from two bad tasks, and bound the starts of a bad one, even if it commits before it fails;
- notice an outage that hits only new launches;
- give back the nudges that an outage used up, because rejected claims use the same two;
- survive a restart of `serve`.

**Doctor.** It checks git 2.41 or later for `GIT_ATTR_SOURCE`, `gh`, the variable, the settings that switch it or the hooks off, and folder trust.

**Done when:** every trial has a written answer, and each parity cell that it proves names its test; a live chain of two dependent tasks on a scratch repository completes when the user merges; one real task of this repository survives a kill of `serve`, can be opened by the user while it runs, and is built; the contract test passes on the real CLI; in an interactive session, a 10-second command of the main agent returns control within 6 seconds, and its end wakes the agent; a session in an untrusted folder is refused with the fix; after an outage as the trials showed it, the blocked tasks go on without a reply, and two bad tasks alone cause a bounded number of starts.

### PR 3: Codex

Scope: the extraction of `jobs`; the adapter on the job supervisor, and the fake's second form; hook trust.

Trials: a commit in a linked worktree; hook and trust behaviour of `codex exec`; the session id in commands and in each hook; whether a hook can add text; whether the agent uses one long wait when asked; whether `Find` can see a session that a person started, without which `worktree_busy` cannot name it; how to tell a turn that ended well from a crash, because `Ended` means both where a session ends with its turn.

**Done when:** the contract test, including a kill of `serve` right after a launch, passes on the real CLI; the live chain of PR 2 completes with Codex as builder; no cell of Codex for a feature built so far is `unknown`; the parity table justifies the missing five-second rule.

### PR 4: gates, milestone checks, contradiction checks

Scope: the extractions listed for PR 4; an explicit job folder for `spindle run` in a task worktree; `cmd` and `remote` gates; plants and proofs; three-tier `gate run` (`--tier edited|affected|full`, optional `[gates]` tier overrides), `gate add`, the approval of a gate; overlap, comparison and swing; the task's checks after each commit; `checking`; the hook before tool calls; the sample repositories. The session-start text and the skills for brainstorming and task writing name `gate add` for rules that the user states. The user still merges.

**Done when:**

1. One suite passes on the three sample repositories, with a patch plant, a command plant on a binary file, and a check on another machine that is offline once.
2. A gate that fails on trunk, or that a plant does not break, is refused. A changed `versions` output starts a new proof.
3. Only the approval makes a gate block. Of two proposals that pass alone and fail together, the second approval is refused.
4. An overlapping rule without a verdict stops `gate add`. A change outside a gate's `inputs` does not run it.
5. Two contradicting gates, or a gate and a task's own check, block a task in its third round and are both named. After the user changes one, the task goes on by itself.
6. A gate that is approved while tasks are in each state reaches every candidate that has not landed.
7. `task add` refuses a check that passes on trunk. A milestone that breaks later is reported to the builder unasked. An edited copy of a check has no effect.
8. A correction during a gate run stops the gates, and their late result changes nothing. During a remote check it also closes the pull request. A spec change while the task is blocked by a broken main reaches the builder before a new candidate is built.
9. The same gate failing twice starts a fresh session. Conflicts from other landings block nobody.
10. A gate or a task check that hangs, and a remote check that never reports, end in `blocked` within their limits. A `spindle run` job of two hours keeps the lease.
11. A builder that changes folder still cannot approve or add tasks. A tool call from a session of an earlier attempt is refused, and the first call of a new session is not.

### PR 5: end review, merge policy, landing

Scope: the reviewer role; questions; cross-vendor review selection, diff-coverage validation and sharded review; `reviewing` and `merging`; types of change and opt-in surgical fast-path; `land.Backend` with its first implementation; `task approve` for a task.

**Done when:**

1. A task lands on a scratch remote without a human. The crash test covers gates, review and landing.
2. A stale tree, a stale review, an old attempt and an unproven gate each prevent a landing. A whitespace-only change makes a review stale, and so does a correction without a code change.
3. Of two finished tasks with different files, one lands and the other keeps its review and its approval. Two tasks that finish together both land, also when the first is cancelled or loses its permission in the lane. A backend that never answers ends in `blocked`. A task added during a gate run does not restart the gates.
4. A builder that answers findings without a code change gets a second review, and unresolved findings do not land.
5. With two broken gates on trunk, two repair tasks land one after the other, and no other builder is blamed.
6. On each sample repository, a change of a declared type waits, holds neither slot nor lane, and lands after approval. If trunk touches one of its files first, the approval is void.
7. A payment change outside the declared paths waits when the reviewer names the type. So does one in a type without paths, or that the reviewer is unsure about; an unrelated change merges, and `status` warns. A type added after the review makes the change wait. With `merge = "auto"` on the first day, all of them land by themselves.
8. A branch that opens its own type in `control.toml` still waits. So does a loosened gate.
9. A planted task whose tests pass but whose new part is never reached is stopped by its `deliverable` entry.
10. A review of an earlier state is no proof, unlike in the old engine, where an accepted failed review also covered later repairs ("final review not current"). A review ends with findings. The next session commits a file that no finding names, and blocks. The user replies, and the task is finished. It does not land until a review has passed for a key with that file. A `reply` to a task that was blocked after failed reviews is not a pass.
11. Cross-vendor review selection honors `[review].cross_vendor` (`"prefer"` falls back with a note when only one vendor is configured, `"require"` blocks); a reviewer report with partial coverage or omitted diff files is refused for `verdict = "pass"`; diffs above `shard_lines` shard cleanly by file or module; an opt-in surgical change skips LLM review only when within its line limit, backed by a regression test, green on full gates, and outside sensitive paths.

### PR 6: comparison

Which parts around the graph earn their cost? The graph itself stays.

- **Work.** Eight dependent tasks of real feature size on one repository: two chains, a change that breaks an interface of two later tasks, and at least three tasks that can run at the same time.
- **Setups.** Spindle, against a lead session that starts the same tasks, each with its own session, worktree and fresh reviewer, and a merge queue. Three runs each, too few to prove a small difference.
- **Judge.** Hidden checks and planted traps, not written by a builder.
- **Measures.** Accepted tasks, also per unit of cost; time to the last landing; idle time between "unblocked" and "started"; tasks started twice or never; failures that only the joined result showed; human interventions; tokens of the control plane.
- **Per part.** How often each changed the result, and its cost: milestones, end review, gates, contradiction checks, lease, stopped harnesses. A part that never changed a result is proposed for removal, unless the crash test shows a failure that it covers.

**Done when:** tasks, measures and the reading of each outcome were committed before the first run; all runs are reported with raw records; each part has a proposal to keep, change or remove; the user has decided.

### PR 7: trial on a larger external repository

Scope: use spindle there as its owner would, when the user is ready.

**Done when:** ten real tasks landed, at least three of them dependent; every intervention and wrong merge has a written cause; no core change names that repository's stack; the user has decided whether to stay.

### Later PRs

| PR | Scope | Done when |
|---|---|---|
| 8 | Measures and rolling behavioral telemetry in closed records / run logs (diff lines, wall time, compaction count when exposed, cross-vendor vs same-vendor first-pass review rate, diff coverage, post-land fix/revert follow-ups), stored local results, upkeep tasks, a daily run of all gates on trunk because selection can miss, packing of closing lines, deletion of old raw records, mutants on changed lines as a report, planted bad diffs for questions, the metrics skill | a repeated `gate run` runs nothing; no skipped check fails after planted breaks; a reviewer flags each planted diff; behavioral telemetry surfaces in `status` and upkeep reports without static model labels; one trigger can open a second task after the first closed, and a trigger that disappears cancels its task; packing beside an open candidate causes no conflict |
| 9 | `human` entries, needs on a condition, parts, `approve` and `reply` in more states, `reopen`, recheck tasks | approving one of three parts lands only its files and starts its dependents; approvals and comments given meanwhile all take effect; a landed part can be reopened and landed again, also after the task closed; a reopened condition reaches running dependents and rechecks closed ones; no timeout ends the wait |
| 10 | Adapters for Antigravity and Copilot CLI, the remaining five-second mechanisms, the delegation nudge. The present refusal of background commands in subagents is replaced | the contract test passes on each real CLI; no parity cell of a tested harness is `unknown`; where the rule applies, a 10-second command returns control within 6 seconds and its end wakes the agent; polls are counted; only an orchestrator past its limit gets a nudge, once per message |
| 11 | `executor/small`, its profile (1-level max JIT sub-split depth, configurable stronger `planner` role, high-risk change-type escalation), the engine changes. First compare the old process with a plain loop that has the same outside checks | a named small model completes a task and passes the core's gates; the share of completed tasks is measured for both processes; sub-splitting stops at 1 level and escalates high-risk change types instead of micro-splitting; without a stronger reviewer, a profile never reviews itself at the end; each deleted rule has a named core test |
| 12 | Plugin loading, CI design with one language adapter, gate detection, stack templates and fast-tier DAG task proposals (when `full` exceeds threshold without `edited`/`affected`), UX, debugging and test-first skills | both plugins work without a core change that names them; a crashing adapter causes a full run; a template that fails its proof is not added; slow `full` suites without fast tiers propose a DAG task respecting human gating; the generated CI runs the same gates as landing |

## Decisions

**By the user, binding here:** whole features for frontier models, small ones through the old engine, which is open to refactoring; a task graph with deterministic, pushed dispatch; one end review, milestone checks that the builder did not write, a check that the real deliverable is used; a small metrics core for any stack; affected checks; no cap on blocking checks, but path scope, human approval and a search for contradictions; automatic merge by type of change, fully open from the start if the user wants; the five-second rule where the harness wakes the agent; harness parity; a delegation nudge that never blocks; conditions that belong to a human; a comparison and an external trial after landing works.

**Where the evidence disagrees.** The user's decision stands.

- **No cap on blocking checks.** One account of a system stopped by its own rules argues for a hard cap (Yegge: 650 refusal points, cut to 14).
- **Most types merge automatically by default, and everything can from the start.** The published accounts select low-risk changes. None was found that merges high-risk types on gates and an agent review alone.
- **Dispatch by a task graph.** No controlled result. One vendor's upfront graph did not help.
- **The orchestrator keeps only conclusions.** Short notes lose part of what was learned, so reports link raw records.
- **Nudge per user message at 20,000 tokens.** No source for any number. Total context may be the better trigger.
- **Four tested harnesses.** Users of small models name OpenCode and Pi most: a question for PR 11.
- **Central batches as the way to scale.** One of three designs that work in public.

**Defaults of this spec.** The user can overturn each.

- **Closing deletes the folder and writes one small file per task.** With a shared file, every waiting task conflicted with every landing.
- **An `accept` entry names only a gate that is on trunk.**
- **A check that binds only one task needs no separate approval.**
- **A new gate runs as `proposed` first. Its approval is separate from the merge policy, also under `merge = "auto"`.**
- **A type of change without paths rests on the reviewer alone.** What the reviewer misses merges.
- **A type that the user adds must state `means` and `merge`.** Without them the file is invalid. The other choice is `ask` as the default.
- **An approval is bound to the content of the change, not to one commit.**
- **A separate `control.toml`.** `config` is imported by 13 packages.
- **Commands and landings push straight to trunk when the server allows it.** Pull requests for task files would delay the dispatch.
- **A repository needs a remote.**

**Earlier roadmap items.** Worktree executor and GitHub integration: PR 1, 4 and 5. Other harnesses: PR 3 and 10. Policy profiles: PR 1, 5, 10 and 11. The finishing skill is replaced by landing in the core. Gate detection for a new repository, the debugging and test-first skills and UI checks: PR 12. Task tree view: text in PR 1. In the backlog, not dropped: repositories without a remote, an HTML view, a state machine for jobs, classification of rulings, estimates, cost budget, push notifications, SARIF, signed releases, removal of the legacy setup, other forges, GitHub Enterprise, sessions on remote machines, Cursor and OpenCode.

## Out of scope

- Several machines that dispatch, and several repositories, which come later by the user's decision.
- Automatic splitting of a task, stacked branches, and implementing a second landing backend in PR 5 (the `land.Backend` interface stays compatible with batched landing and custom git backends).
- Opening a Codex, Antigravity or Copilot session while it runs. It needs an app server for Codex and a terminal multiplexer for the other two **[?]**.
- Tasks that a human does without an agent.
- Blocking mutation gates, until the false alarm rate is known, and selection finer than a package.
- The benchmark, which is parked.
- Protection against a hostile agent with the user's own file access.

