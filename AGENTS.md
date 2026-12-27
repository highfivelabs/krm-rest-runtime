# Rules for every change

**CI runs on every pull request; run it locally first.** The `ci` check
(`.github/workflows/hfl-ci.yml`, which calls highfivelabs/krm-ci) must pass
before a merge. Its hermetic check is `hack/ci.sh`, so run that before you
push: a local pass means the same checks. Add new checks to `hack/ci.sh`;
the `hfl-*.yml` workflows and `.github/dependabot.yml` are rendered by
krm-ci (`task krm:sync` there), so don't edit them here.

Claude reviews each pull request (`hfl/security-review`, and an advisory
first pass in one comment): members' on push, anyone else's once a
maintainer comments `/review`. `live-rerecord.yml` is the vendor
repositories' re-record, which their `live.yml` calls; it is not run here.

<!-- HFL-WORKSPACE: BEGIN (generated from highfivelabs/workspace sync/blocks/public-krm.md by bin/sync-agents; edit it there) -->
## High Five Labs team members

**Outside contributors:** this section isn't for you. Nothing in it is
required of you, and the repository it links to is private. The rules above
are all you need.

If you work at High Five Labs, the team rules also apply here: coord, Linear,
draft pull requests, diagrams and walkthroughs. They live in `highfivelabs/workspace`. Read
its `AGENTS.md` before you start, unless it is already in your context: it is
`../AGENTS.md` in a local checkout under the `highfivelabs/` folder, and
otherwise
`gh api repos/highfivelabs/workspace/contents/AGENTS.md -H "Accept: application/vnd.github.raw"`.

The essentials, in case you can't read it:

- Work in a git worktree inside this repository (`git worktree add
  .worktrees/hfl-142 -b feat/hfl-142-<slug> origin/main`); the main checkout
  stays on `main` (enforced by plugin hook `bin/worktree-guard`; `bin/setup.sh`
  and `bin/sweep-merged` report leftovers and checkouts off `main`).
- Claim the Linear issue in coord before editing (`coord claim HFL-n`) and put
  its key in the branch name and PR title (plugin SessionStart hook
  `bin/coord-start` shows status and warns if unclaimed).
- Open PRs as drafts (`gh pr create --draft`), mark ready only when finished
  and green, and put a ready PR back in draft (`gh pr ready N --undo`) before
  pushing again (enforced by plugin hook `bin/pr-guard`; `preview` label
  invites walkthrough answers without marking ready).
- Never use `[skip ci]` on repos with required status checks; use workflow
  path filters (warned by plugin hook `bin/skip-ci-guard` and reported by
  `factory green-drafts`, HFL-1218).
- Reach Linear with the scripts in the workspace checkout's `bin/` (`linear-issue`,
  `linear-comment`, `linear-issue-create`; the key is in the Keychain). A
  system you can't reach, Notion included: queue the update with its
  `outbox add`, never drop it; a session that can reach it runs
  `outbox sweep` (HFL-1538).
- A tab closes when its session has nothing to do. Finished: `coord
  release -complete`. Waiting only on a person: put the question on the
  Linear issue, then `coord handoff -reason blocked_on_human`. Either way,
  confirm the claim in `coord status`, then in a Rex tab close your own tab
  at once (`rex window close -s "$REX_BLOCK" "$(rex whoami --json | jq -r .window_id)"`). Outside Rex, or if the check
  fails, end the final message with `READY-TO-CLOSE` on its own line, and
  the orchestrator closes it. Put anything asked of you in a file, PR or
  Linear first, never only on screen. Waiting on CI doesn't count: see the
  checks through.
- Get a draft to ready within about 3 hours, and don't abandon it. If it has
  to stay in draft longer, post a PR comment saying what it waits on and
  when it should be ready.
- This repository is public. Issue keys are fine. Internal URLs, customer
  names, credentials and personal details never go in commits, pull
  requests or files.
- The Spectacle method doesn't apply here. The kinds are generated and held
  in place by this repository's own checks.
- A PR carries a walkthrough record, `walkthroughs/<ISSUE>-<slug>.json`,
  committed by its author before the PR is marked ready (no model runs in
  CI; HFL-1239), only when it has an open decision for a person: questions
  with options in the record, a `questions/` or `asks/` file in the diff, or
  the `preview` label (decided by Brandon, 2026-12-22, HFL-1630; supersedes
  HFL-1404's security trigger as a reason on its own). A PR with no open
  decision needs no record and gets no walkthrough page: the `walkthrough`
  status passes with `not needed: no open decision`, and the PR lists its
  choices in a short **Decisions made** section in its description instead.
  When a PR gets a walkthrough page, split questions into **MVP** (`section:
  "mvp"`, needed for an MVP journey; default for old records) and **Details**
  (`section: "details"`, deeper design questions; unanswered details can be
  marked set aside and filed to Linear rather than blocking merge, HFL-1632),
  the record holds no internal URLs, and
  if it changes a UI it carries `screens`: before and after screenshots and a
  recording of any interaction (factory `hack/walkthrough/screens.mjs`,
  HFL-1401). A PR that contradicts a recorded decision is a blocking finding
  and goes back to draft. Findings go to Linear the same day. The page
  link goes on the Linear issue, never in the PR, and neither holds internal
  URLs. Details: workspace `docs/walkthroughs.md`.
- Open items go to Linear within the hour, but file less (decided by Brandon,
  2026-12-26): make a small fix in code the PR already changes there; add to
  an open issue that covers it before creating one, and say why none did; one
  issue per review, with a checklist (a finding needing its own decision or
  owner gets its own); a merged PR closes what it finishes, with a comment on
  anything left. Always record security findings and what waits on a person.
- Size issues 0, 1, 2, 3, 5 or 8 by PRs, files and decisions needed from a
  person, not hours (HFL-1328). Bigger work is a parent issue that is split;
  its points are the sum of its children. No 13 or 21. At close, record
  elapsed time, agent effort, time waiting on people and one reason for any
  gap. Points measure scope, not time. Anchors: workspace `docs/estimating.md`.
- Give every issue a size, a project and a milestone when you create or claim
  it (HFL-1736). An issue in the product's MVP project is in the MVP: add work
  it turns out to need the same day, and leave taking issues out to a person.
  Report measured progress, never a duration estimate or a forecast date, and
  the MVP's open issues beside the full total, never one alone.
  Details: workspace `docs/coord-and-linear.md`.
- Push back with evidence, and pressure-test ideas; don't defer (HFL-1172,
  HFL-1338). Agreement comes from evidence, never from who said it. Don't
  just agree: when there is an empirical case or a strong reason against a
  proposal, the requester's included, lead with it before carrying the idea
  out. When a person disagrees, check again before you reply: if the
  evidence still supports you, say so and show it. Change position only for
  a new fact or a better argument, and say which. Never take back a correct
  claim to keep things smooth. Settle questions with a test, a measurement
  or primary sources, and mark guesses as guesses. Raise a concern when a
  decision looks wrong. The person decides: carry the decision out and
  record the disagreement in the decision's alternatives.
- Repeat back the design. After a turn that shapes or corrects a design,
  play the model back as short numbered points, then name the one point you
  are least sure of, as a question with your lean. Do it before work goes to
  a builder.
- The details serve the first principles (HFL-1376). Detailed decisions
  must still hold when you step back to the design's primitives, and
  object-level simplicity is a goal. Establish and agree the first
  principles before posing detailed questions; a primer names them;
  each recommendation says which it serves and whether it adds a concept,
  kind or field (an addition argues against the simpler option); a question
  born of an earlier detailed decision says so; after a batch of answers,
  replay the whole object model and check it still reads simply.
- Act on a request. When a person asks for a fix or an investigation, start
  it and report; don't ask permission. Leave to a person only credentials,
  money, legal, unsettled product or design choices, and merges.
- Work handed to a person is ready to use (HFL-1501). Do what a command line
  or browser session can do yourself. What is left says what to do, where,
  why a person and what happens next; a command to copy sits alone in a code
  block; an approval is one script the person runs. Never read a secret from
  the clipboard or print it.
- Upstream work is a person's (HFL-1508). Agents draft it and never send it.
  Follow each project's policy and never hide AI use. The person reads and
  can explain every line, writes the summary and is the only author: strip
  agent co-author lines and session links. Details: workspace
  `docs/upstream.md`.
- Put merge order on the first line (HFL-1594). When a PR must merge before
  or after another, start its body with `Merge before:` or `Merge after:`
  and the PR reference, above the summary and outside any fold. A PR
  targeting a non-default branch starts with `Merge after:` naming the PR
  whose head is that branch. `bin/pr-guard` checks stacked PRs on create and
  ready, and `bin/merge-list` shows the order beside each PR.
- Say why it matters (HFL-1508). Every issue and PR states why and its impact
  radius (who or what is affected, seen or hypothetical); a PR body starts
  with a two-line summary a person can read cold, immediately below the
  merge-order line when present. Our own repositories keep
  AI co-author lines and agent-written descriptions.
- The PR title and body become the squash commit (HFL-1552). Title: the
  issue key, then an imperative summary that stands alone in a log ("HFL-142:
  Split Policy logic from PolicyBinding", never "Fix bug" or "Phase 1"). Body:
  the summary, then the problem, why this approach and its
  shortcomings; it never use internal links, and a generated change says what generated it and
  how to regenerate. Re-read both against the final diff before marking ready
  (the title and summary are checked by plugin hook `bin/pr-guard`).
- Words: never call people "resources"; "ask" is only a verb, so write
  "request" or "question".
- Repos record decisions, never quotes (HFL-1137). In specs, question files,
  decision and changelog entries, sprint notes, docs, commit messages and
  pull request bodies, state what was decided as a plain, assertive
  sentence; "decided by Brandon, 2026-12-09" is fine, a person's own words
  are not. State the settled meaning and lose no information. Linear and
  Notion meeting notes are exempt; a test persona in a `.feature` is fine.
- Question files live in `questions/` (HFL-1240). A question file holds a
  question, its options, a recommendation and the answer. "Ask" is only a
  verb: write "question" or "request" for the noun. A repository that still
  has an `asks/` folder keeps writing there until its rename PR; tools read
  both. Never rename a repository's folder outside that PR.
- Branches plan, main deploys (decided by Brandon, 2026-12-14, HFL-1292).
  Unreviewed branches and pull requests run read-only checks, dry runs and
  plans only; they never hold write-capable credentials. Every write-capable
  GitHub Actions secret lives in an environment whose deployment branch
  policy allows `main` only, never as a repository or organization secret.
  Only read-only secrets required by pull request checks (such as
  `CLAUDE_CODE_OAUTH_TOKEN`) may sit outside a `main`-only environment.
<!-- HFL-WORKSPACE: END -->
