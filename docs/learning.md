# How prism learns

Learnings, lessons confirmed on GitHub after a merge, the learnings chat, decisions, nightly dreaming and re-reviews. Back to the [README](../README.md).


Learnings are plain markdown that go into every review and every verifier.

**prism learns only from pull requests merged into each repository's main branch.** The main branch is set per
repository in Settings → Repositories (`main`, `master`, `production`…); left empty, it is the repository's default
branch on GitHub. prism still reviews pull requests into any branch, but what it learns waits for the merge:

- Lessons from people's replies and resolved threads on prism's comments are **held** while the pull request is open,
  and applied when it merges into the main branch (a rule, or a proposal in the learnings chat, as below).
- **The PR's people confirm them on GitHub first.** When it merges, prism asks in each lesson's own review thread
  (one comment in the conversation for the rest, at most five lessons): "Merged. Before prism remembers this for
  future reviews: > … React 👍 to keep it, 👎 to drop it, or reply with a correction." It mentions the PR's author
  and the people who argued, once each. A 👍 from someone with write access keeps the lesson, a 👎 drops it, a reply
  corrects it (prism posts the update and waits for a 👍), and people who disagree leave it to an admin. Nobody
  answering in 7 days hands it to an admin on the Learnings page (or applies it, if you choose). They never need an
  account in prism: `@<your app> keep`, `@<your app> drop`, `@<your app> change: <text>` and `@<your app> lessons`
  work in the PR.
  "Ask the PR's people to confirm lessons on GitHub" is on by default per repository; with posting held, the question
  waits on the Learnings page for you to send it.
- When it closes without merging, or merges into another branch, the held lessons are dropped and the review page
  says why ("Lessons from this PR weren't learned: it was merged into release/1.2, not main."). Reopening a closed
  pull request holds them again.
- Learning from merged pull requests, link learning and nightly dreaming only read pull requests merged into the main
  branch. Which branch a pull request merged into is decided when it merges, so changing the main branch later only
  affects later merges.
- Direct pushes to the main branch, without a pull request, are never learned from: there is no review or discussion
  to learn from.
- Outcome statistics, Insights and the category priors still count every decision: they measure what happened to
  prism's findings, they don't add rules.


| Source | Where | How it grows |
|---|---|---|
| Team | `learnings/*.md` in this repo, built into the binary | PRs to this repo |
| Everyone on a repo | `.github/prism/learnings.md` committed in that repo, read from the PR's base branch | PRs to that repo |
| Your prism, one repo | The repository's rules in prism's database | Threads the team resolved after arguing, "Dismiss and teach", proposals applied in the learnings chat, the learnings chat, merged PRs' resolved threads, the Learnings page, nightly dreaming |

Repo-specific rules come from `.github/instructions/claude-review.md` on the PR's base branch.

Learnings are per repo. When a personal learning proves itself, commit it to that repo's `.github/prism/learnings.md` so everyone reviewing the repo gets it.

Already have review guidelines in markdown? On a repository's Learnings page an admin can **Import from file**: prism proposes the rules with them folded in (added, merged, duplicates and conflicts listed) and nothing changes until it is applied. Committed `CLAUDE.md`, `AGENTS.md`, `REVIEW.md` and `.github/instructions/` files are read by every review already.

## Talking to prism about its rules

The Learnings page has a chat for each repository (**Chat** in its header). Tell prism what a review missed and in which pull request, paste a
reviewer's comment, ask why a rule exists or ask it to tidy the rules. It reads the code and the PR (its diff, the
review comments, its own review), and you see what it reads and thinks while it works. It answers and proposes
changes: rules to add, edit or remove, and a `prism eval` regression case when it missed something on specific
lines. **Nothing changes until an admin applies the proposal**, after unticking or rewording any change.

**Merged pull requests.** When a PR in a listed repository merges into its main branch, prism reads its review threads once. Every
resolved thread a person started is a point the team agreed mattered; the model compares them with prism's own review,
and the points prism missed that make a general rule are posted in the chat as a proposal, waiting like any other.
"Learn from merged pull requests" (on by default) turns this off per repository.

## Your decisions

When you submit, prism records what you did with each finding (posted, posted after editing, skipped) in
the `decisions` table. "Dismiss and teach" records a dismissal.

**Watching PRs.** For repos with watching on, prism follows the comments it posted (each carries a `prism:fp`
marker) through GitHub's review threads, on webhook events and every 15 minutes (without a live webhook) until the PR closes:
*addressed* (the commented lines changed), *disputed* (someone replied without changing the code; the reply is kept),
*resolved* (no change, no reply) or *ignored* (merged untouched). Each is a decision row.

**Following up.** prism answers its own threads. When someone replies, it reads the reply and the PR's current code:
if the code is fixed or the reply is right it says so and resolves the thread, otherwise it explains once why the
problem is still there (at most three replies a thread, never to bots). When the code under a comment changes, it
checks the fix and resolves the thread. When the team resolves a thread they argued without changing the code, prism
learns the rule their reply implies, once the pull request merges into the main branch. Only people with write access
teach it, and a lesson about security, data or a high-severity bug becomes a **proposal** an admin accepts on the
Learnings page, never a rule on one person's word.

**Dreaming.** Each night (its time and switch are on the Schedules page), prism consolidates every repo's rules from what the team did with
its findings on pull requests merged into the main branch (decisions on open pull requests wait; those on closed or
other-branch ones are never used for rules), following ACE (arXiv:2510.04618) and ExpeL (arXiv:2308.10144). The model proposes operations
(keep, edit, merge, retire, mark a conflict, add) and code checks each: helpful and harmful counts come from the
decision log, a rule is retired only when the evidence goes against it, a new rule needs dismissals on two pull
requests (a GitHub reply counts only from someone with write access, and dreaming never adds a security, data or
high-severity rule by itself), edits must keep every identifier, and a night that would shrink the rules by more than 30% is refused.
Retired rules go to an archive, every change keeps a backup (the newest 50), and the Learnings page has preview, apply and undo.

These decisions feed back into later reviews of the repo:
- If a category has at least 8 decisions and you post fewer than 15% of them, its findings are no longer preselected.
  High-severity security, bug and data findings are exempt.
- If you post more than 60% of a category, its findings rank higher.
- A new finding that resembles 2 or more past dismissals in the same category is skipped without verification
  (except high security, bug and data findings, which are always verified).
- `GET /api/stats?repo=owner/name` shows the per-category rates (without `repo`, every repository's).

Re-reviews continue from the last review, never from zero:
- If only the base moved (a rebase or a merge of the base branch), the earlier result is copied with no model call.
- After a push of new commits, the reviewer is told what changed since the last review. Verdicts carry over for
  findings whose lines did not change. The review page says "Continued from review X: N files changed since abc1234".
- After a force-push or a rebase that changed the patch, prism compares the change file by file. A file whose change
  is the same keeps its findings (lines moved), their verdicts and what you did with them; only changed and new files
  are reviewed; findings in files no longer in the PR drop out, and the review lists them.
- Run again with no new commits starts nothing: it offers **Re-check findings only** (only the verifier runs, over the
  last review's findings, with the current model and prompts) or **Review again from scratch** (a full review).
  Automatic reviews never review a commit prism already reviewed; `@<your app> review` there answers "already reviewed at
  this commit" with the link.
- After a provider, model or prompt change, only what changed is reviewed and the carried findings are verified again with the
  new engine instead of keeping their old verdicts.
- A failed or stopped review has **Resume**: what it finished (review shards, verdicts, the explainer) is kept and only
  the rest runs. A review cut off by a restart resumes by itself once.
- Carried findings keep their posted state: a comment already on GitHub is never posted twice.
