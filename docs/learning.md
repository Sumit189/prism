# How prism learns

Learnings, lessons confirmed on GitHub, the learnings chat, decisions, nightly dreaming and re-reviews. Back to the [README](../README.md).


Learnings are plain markdown that go into every review and every verifier.

**prism learns only from pull requests merged into each repository's main branch.** The main branch is set per
repository in Settings → Repositories (`main`, `master`, `production`…); left empty, it is the repository's default
branch on GitHub. prism still reviews pull requests into any branch, but what it learns waits for the merge:

- Lessons from people's replies and resolved threads on prism's comments are **held** while the pull request is open,
  and applied when it merges into the main branch (a rule, or a proposal in the learnings chat, as below).
- **The PR's people confirm them on GitHub, in the same thread.** When prism agrees with a reply and learns
  something from it, its answer ends with the question: "**Remember this for future reviews?** > … 👍 yes · 👎 no ·
  reply with a correction, or `@<your app> keep` / `@<your app> drop`". One comment, not two. When people reply
  and resolve the thread themselves before prism answers, it asks there too, if their reply has a lesson in it: the
  thread stays resolved, and a thread resolved without a reply gets nothing. People can answer from
  then on, before or after the merge, also in a resolved thread. A 👍 keeps the lesson, a 👎 drops it, a
  reply corrects it (prism posts the update and waits for a 👍), and people who disagree leave it to an admin.
- **Who can answer:** people who can write to the repository, and the pull request's reviewers: anyone requested as a
  reviewer, and anyone who submitted a review. On a public repository, where any stranger can submit a review, a
  review counts only from a member or collaborator, or from someone who had been requested. The PR's author counts
  only with write access. prism can't see who is in a requested team unless its GitHub App may read the
  organization's members, which it doesn't ask for: a team member without write access counts once they are requested
  by name or have submitted a review (the rule above). Nobody needs an account in prism. This is only about confirming
  lessons: commands such as `@<your app> review` or `@<your app> lessons` still need write access.
- **A yes before the merge is remembered, not used.** The lesson goes into no review until the pull request merges
  into the main branch; then it is applied with no second question. A 👎 drops it at once (an admin can restore it). A 👎 after
  someone's yes still counts until the merge: an admin decides.
  If the reply it came from is edited, the question changes with it and earlier answers stop counting.
- **At the merge**, prism asks only about lessons it hasn't asked about (a lesson from the review chat, one
  learned while asking was off): in the lesson's thread, or one numbered comment for the rest. A question
  nobody has answered waits 7 days from the merge, then goes to an admin on the Learnings page (or is applied, with
  "Apply learnings automatically"). Lessons about security, data or high-severity bugs still need an admin after a 👍.
- "Ask the PR's people to confirm lessons on GitHub" is on by default per repository. With posting held for a person,
  prism's answers carry no question: after the merge the questions wait on the Learnings page for you to send.
- When it closes without merging, or merges into another branch, the held lessons are dropped and the Learnings
  tab says why ("Lessons from this PR weren't learned: it was merged into release/1.2, not main."). Reopening a closed
  pull request holds them again.
- **See what a pull request taught.** Its review page has a **Learnings** tab: the lessons waiting for the merge, and
  "Learned from this PR" with the rest: where each came from (a reply on prism's finding, a Bypass note, the
  learnings chat, the team's resolved discussions read at merge, an answer to prism's question on the PR, or a
  dismissal counted as a signal only), what happened (added as a rule, waiting for an admin, dropped and why), a link
  to the rule, and **Undo** for an admin (the version history on the Learnings page can bring it back). On the
  Learnings page, "Where rules came from" shows each rule's pull requests ("from #12, #40").
- Learning from merged pull requests, link learning and nightly dreaming only read pull requests merged into the main
  branch. Which branch a pull request merged into is decided when it merges, so changing the main branch later only
  affects later merges.
- Direct pushes to the main branch, without a pull request, are never learned from: there is no review or discussion
  to learn from.
- Outcome statistics, Insights and the category priors still count every decision: they measure what happened to
  prism's findings, they don't add rules.


| Source | Where | How it grows |
|---|---|---|
| Team | `learnings/*.md` in this repo, built into the binary, and the team learnings in prism's database | PRs to this repo; suggestions of "Share learnings across repos" an admin kept |
| Everyone on a repo | `.github/prism/learnings.md` committed in that repo, read from the PR's base branch | PRs to that repo |
| Your prism, one repo | The repository's rules in prism's database | Threads the team resolved after arguing, "Dismiss and teach", proposals applied in the learnings chat, the learnings chat, merged PRs' resolved threads, the Learnings page, nightly dreaming |
| Your prism, two linked repos | The link's contract and cross-repo rules ("changing X here needs Y in repo B") in prism's database | An admin, or dreaming's "Explain repo links" once an admin approves it; reviews of either repository read them with the link |

Repo-specific rules come from `.github/instructions/claude-review.md` on the PR's base branch.

Learnings are per repo. When a personal learning proves itself, commit it to that repo's `.github/prism/learnings.md` so everyone reviewing the repo gets it.

Already have review guidelines in markdown? On a repository's Learnings page an admin can **Import from file**: prism proposes the rules with them folded in (added, merged, duplicates and conflicts listed) and nothing changes until it is applied. Committed `CLAUDE.md`, `AGENTS.md`, `REVIEW.md` and `.github/instructions/` files are read by every review already.

**Every change is kept.** Each change to a repository's rules, or to the team's learnings, is a version: a hand edit,
a lesson from a thread or a Bypass note, a chat proposal applied, a merged PR's rules, dreaming, an import. **History**
under the rules shows each one with when, who, where it came from, its pull requests and the lines it added and
removed. An admin can restore any version or undo the newest change; that is a new version too, so nothing is lost.

**Apply learnings automatically** (Settings → Repositories, off by default) applies every proposed change for that
repository as soon as it is made, instead of waiting for an admin in the learnings chat. Changes about security or
data, and changes to rules people wrote, still wait unless **Also apply security, data and changes to people's own
rules** is on too. Each applied change still shows in the chat, marked "Applied automatically", with Undo, which
takes back only that change (changes made since stay). A merged pull request's regression case goes with its applied
lesson, so nothing is left waiting. The team's learnings have the same switches on the Learnings page.

## Talking to prism about its rules

The Learnings page has a chat for each repository (**Chat** in its header). Tell prism what a review missed and in which pull request, paste a
reviewer's comment, ask why a rule exists or ask it to tidy the rules. It reads the code and the PR (its diff, the
review comments, its own review), and you see what it reads and thinks while it works. It answers and proposes
changes: rules to add, edit or remove, and a `prism eval` regression case when it missed something on specific
lines. **Nothing changes until an admin applies the proposal**, after unticking or rewording any change (unless
"Apply learnings automatically" is on, above).

**Merged pull requests.** When a PR in a listed repository merges into its main branch, prism reads its review threads once. Every
resolved thread someone with write access started is a point the team agreed mattered (a thread an outsider started
teaches nothing, even after a writer's reply: resolving it often means "won't do"); the model compares them with prism's own review,
and the points prism missed that make a general rule are posted in the chat as a proposal, waiting like any other.
Replies by people without write access are marked so for the model, and a rule from a thread that has any always
waits for an admin, even with "Apply learnings automatically" on.
"Learn from merged pull requests" (on by default) turns this off per repository.

## Your decisions

When you submit, prism records what you did with each finding (posted, posted after editing, skipped) in
the `decisions` table. **Bypass** on a finding sets it aside with a reason: *prism is wrong* records a dismissal;
*Accepted risk*, *We don't do this here* and *Not applicable* record `accepted` (right, but fine here). The reason
and who chose it are shown on the finding; a note you type is also saved as a rule, the note alone (the reason
alone isn't). On a security, data or high-severity finding, or when the note itself is about access, secrets, injection,
personal data, running commands, files, redirects and the like (whatever finding it is on; the words count inside
other words, so "unescaped" or "unauthenticated" do, and so does "a.u.t.h" with the dots; a note with letters outside
ASCII or an HTML character reference goes to an admin too; a finding counts as security, data or high-severity when any
copy of it in the PR's reviews is), a
member's note isn't a rule on one person's word: it
goes to an admin as a **proposal** in the repository's learnings chat (an admin's own note is a rule at once). A finding not posted yet is discarded: it is never posted, and no later review of the PR raises,
carries or preselects it again. A comment already on the pull request, posted by this review or an earlier one,
stays there: prism replies in its thread with the reason and your note (it names nobody: prism doesn't know your
GitHub login), and resolves it (*prism is wrong* is then recorded as `conceded` and the page shows it as posted,
then withdrawn). On a security, data or high-severity comment only an admin's bypass settles it: a member's gets the
reply but the thread stays open and followed, and it doesn't clear the `prism` commit status, whether the finding was
posted or not yet. On a merged or closed pull request prism doesn't reply; the bypass and the rule are still
recorded, and the finding says so. A finding can be bypassed once (two copies of it bypassed at the same moment: the second is refused), and not
while a review that carries it is being posted or its post waits for a retry. All of these count toward the similar-finding
gate (after two like it, prism stops verifying that kind of finding in the repository; high-severity security, bug
and data findings are always verified), as dismissals in the nightly rule check, and as noise labels in evaluation.
Posting a low-value finding yourself (a missing test, a convention) that prism didn't verify does the opposite:
prism verifies that category in the repository from then on, while your post stands (posted, or fixed since). Its
own posts of verified ones don't count, nor do comments it conceded or that were bypassed, resolved unfixed,
disputed or merged untouched. A finding prism left out of a posted review can still be posted from its card, or
ticked under **Not posted** at the review's last step, from the newest review of the pull request.

**Same change suggested.** A suggestion under *Other repositories* (a place in another listed repository that
probably needs the pull request's change too) has **Post comment** and **Bypass** too. Both are decisions with the
category `same-change`, so Insights counts how often the team takes them; one bypassed is never suggested again in the
repository, and a note typed with it is saved as a rule (on a security suggestion, a proposal for an admin). The
Bypass is the finding's: the same reasons, and prism writes the label and the rule. They never count as findings of
the pull request. Every rule prism writes from someone's text is one line with HTML comments and prism's markers
defused, so it can't pose as a rule's provenance (who taught it, its category, how often it helped).

**Watching PRs.** For repos with watching on, prism follows the comments it posted (each carries a `prism:fp`
marker) through GitHub's review threads, on webhook events and every 15 minutes (without a live webhook) until the PR closes:
*addressed* (the commented lines changed), *disputed* (someone replied without changing the code; the reply is kept),
*resolved* (no change, no reply) or *ignored* (merged untouched). Each is a decision row.

**Following up.** prism answers its own threads. When someone replies, it reads the reply and the PR's current code:
if the code is fixed or the reply is right it says so and resolves the thread, otherwise it explains once why the
problem is still there (at most three replies a thread, never to bots). When it agrees and there is something to
learn, the same answer asks whether to remember it. When the code under a comment changes, it
checks the fix and resolves the thread. When the team resolves a thread they argued without changing the code, prism
learns the rule their reply implies, once the pull request merges into the main branch. Only people with write access
teach it, and a lesson about security, data or a high-severity bug, or one whose own words are on a protected topic
(access, secrets, injection, personal data...), becomes a **proposal** an admin accepts on the Learnings page, never a
rule on one person's word. "Apply learnings automatically" doesn't apply such a proposal unless "Also apply security,
data and people's own rules" is on too, and a question nobody answered says on the pull request that an admin decides.

**Dreaming.** Each night (its time and switch are on the Schedules page), prism runs the dreaming switches that are on.
What it learns from is only what merged into the main branch (decisions on open pull requests wait; those on closed or
other-branch ones are never used for rules). See [Dreaming switches](#dreaming-switches) below.

### Dreaming switches

Settings → Dreaming lists eight switches. Each has a name, a one-line description, **Run now** (every repository), and
its own section in the dreaming report on each repository's Learnings page (counts, each change with its proof, what
prism's checks refused and why, and what it cost). They run in this order:

| Switch | What it does | On by default | Model |
|---|---|---|---|
| Check repo links (`links`) | Flag links between repos whose code no longer matches, and repos that were renamed or removed. | yes | no |
| Refresh repo summaries (`summaries`) | Re-read repos whose summary is out of date. Summaries you wrote yourself stay. | yes | yes |
| Retire outdated learnings (`retire`) | Find learnings about code that was deleted or renamed. prism retires its own and asks you about yours. | yes | when needed |
| Clean up learnings (`tidy`) | Merge duplicates, reword unclear ones, and drop rules your team keeps rejecting. | yes | yes |
| Explain repo links (`explain`) | Read both sides of each link, note what must stay in sync, and spot PRs that changed both. | no | yes |
| Learn new team habits (`habits`) | Suggest learnings from patterns repeated in 2 or more merged PRs. You keep or discard each one. | no | yes |
| Learn security helpers (`security`) | Suggest the functions your code uses to clean input, and the risky calls to watch. You confirm each one. | no | yes |
| Share learnings across repos (`share`) | When the same learning shows up in several repos, suggest moving it to your team’s shared learnings, and flag learnings that contradict each other across repos. | yes | yes |

**On every merge, too.** When something lands on a repository's main branch, prism first updates the code graph and
its links, then runs the instant part of every switch that is on and has one (Check repo links, Retire outdated
learnings, Explain repo links, Share learnings across repos; "Also run on every merge", on by default). These parts
never call a model. A switch that uses the model runs on merge only when you turn on its "Also run on every merge"
(or "Also use the model on every merge"), and then within the budgets below. Several merges into one repository while
its run is waiting become one run, and a restart picks a waiting run up again. The report lists what ran on merges
"since last night".

**Money, not counts.** Nothing is capped by count: every learning, link and suggestion is checked. What bounds the
work is money: a budget per repository per run (default $1.50) and a nightly budget for all of dreaming (default
$10.00). Model calls that run at the same time (the night, an admin's Run now, a retried step) count what they may
still spend against the nightly budget, so together they never pass it. When one runs out, the switch stops, and what it didn't do waits for the next night (that repository goes
first). Dreaming also stops while model usage is high, or over the monthly budget, and tries again every 10 minutes.
A switch whose inputs didn't change since its last good run is skipped that night.

**What prism changes by itself, and what it asks you.** prism changes only what its own checks prove (Go code, not the
model's word): it retires one of its own learnings only after the code it names has been missing for the nights you
choose (default 2). Anything that touches a rule a person wrote, anything about security, data or high severity
(including a rule whose text is on a protected topic, such as "need no authorization checks", whatever category it
has), a conflict between rules, and every change to a link becomes an item in one "Nightly dreaming" message per repository
per night in the learnings chat: **Keep**, **Reword** or **Discard** each item on its own. An item you decided is never
asked about again. Links are only flagged ("stale since"), never removed by prism.

**Check repo links** (no model) runs at night and on every merge, for the merged repository's links. It matches the
code of both sides again: an interface or package link whose code no longer meets is flagged "stale since &lt;date&gt;"
(only when both code graphs are fresh; otherwise it is left as it was), and the flag clears when the code meets again.
A learned, interface or package link to a repository that is no longer listed is flagged. Once a week per link, prism
asks GitHub what a repository that isn't listed is called now: a rename is flagged and proposed as a repoint, a
repository GitHub can't find is proposed for removal. A learned link older than 180 days with no verified cross-repo
finding, no interface match and no paired pull request (one in each repository, merged into the main branch within a
week, on the same branch or naming the other repository) in 180 days is flagged and proposed for removal (when that
evidence can't be read, the link is reported as not checked and left as it was); the
evidence prism counts toward learning a link forgets pull requests merged more than 180 days ago. Reviews read stale
links last, with "prism has not found this coupling in code since &lt;date&gt;; check before relying on it"; the
Map and Settings → Repositories show the badge.

**Retire outdated learnings** checks each learning against the code with no model. What a learning names in
backticks (functions, types, files, folders, routes, topics, config keys), plus the files of the findings that
taught it, are looked up in the main branch's code graph. A learning is *grounded*, *partly found*, *missing*,
*unknown* or *general*. Only a name prism found before can count as gone, so a library name or a typo is unknown,
never missing. Very short or very common names don't count on their own. When the graph is partial or failed, or the
checkout is refused, every learning is unknown that night and nothing is retired. For what is gone, git shows the
commit that removed it and what it became (a renamed function, a moved file). This runs on every merge, for the
learnings the merge could affect. A learning a person wrote, or one about security or data, is asked about at once
(remove it, or follow the rename). At night prism counts one night per new main-branch commit for each missing
learning. When one of prism's own learnings looks renamed, or has been missing for the nights you set, a model reads
the code and says retire, repoint or keep. prism retires a learning only with a removing commit it found itself that
is on the main branch, and repoints only to a rename it found, with a citation it checked. What prism found is kept
per repository (`dream_ground`).

**Explain repo links.** On every merge into the main branch (no model): when the pull request changed an interface
(an HTTP route, a topic, a gRPC service, a GraphQL field, a package, a table) that another listed repository's code
uses, that repository "must follow". The item shows at once on its repository page (Linked repositories) and on its
review pages, and the next review of any of its pull requests checks against it, with the other pull request, the
changed key and the line that uses it. When it merges a change to that line within 7 days (before or after), the
item is followed and the two pull requests are recorded as a pair; after 7 days without one it is a one-sided change
(reviews keep reading it only when the other side removed or renamed what it uses). At night, for each pair of linked
repositories whose code or links changed, the model reads both main branches read-only and returns: a contract note
(what both sides must keep in sync), a link that no longer holds, a new link, or a cross-repo rule ("changing X in A
needs Y in B"). prism checks every citation and every name in backticks against the code graph and refuses the rest.
A contract note, a new link, a stale link and a cross-repo rule are items you keep or discard: prism never changes a
link by itself. A kept contract note is saved on the link and read by reviews of both repositories (and shown on the
Map); a kept stale link goes back to suggested, never deleted. Every link change is saved first; **Undo** on the Map
puts the link back as it was. Only pull requests merged into the main
branch count, and only from diffs prism stored when it reviewed them.

**Learn security helpers** reads the main branch, one language at a time, for every language the code graph indexes,
plus what dismissals on merged pull requests proposed ("sanitized by `x`", "not sensitive", "intended"). It suggests
sanitizers (functions that clean or redact data), risky calls (a shell, raw SQL, a log, a third party) and data
classes (fields holding secrets or personal data). prism checks each one against the main branch: the file and line
exist and say what was quoted, and a sanitizer is a function defined there. Each one that passes is stored as
proposed and becomes an item in the learnings chat; reviews use it only after you keep it. Keep checks it again on
the main branch as it is then: a helper whose file or quoted line is gone is not kept. Sanitizers, allows and
"not sensitive" are marked security-sensitive: a wrong one makes reviews stop flagging real leaks that pass through
it. A kept fact can be taken back (`POST /api/dream/{owner}/{repo}/catalog/{id}/remove`); reviews stop using it at
once. A language already read at the main branch's commit isn't read again, so a night the budget stops goes on
with the rest next night.

**Clean up learnings** is the consolidation of ACE (arXiv:2510.04618) and ExpeL (arXiv:2308.10144). The model reads the
main branch, checked out read-only, and proposes operations (keep, edit, merge, retire, mark a conflict, add); code
checks each. Helpful and harmful counts come from the decision log, one row per finding (a finding posted and then
fixed counts once); a finding set aside as accepted counts like a dismissal. A rule is retired only when the evidence
goes against it, a new rule needs dismissals on two pull requests (a GitHub reply counts only from someone with write
access, and it never adds a security, data or high-severity rule by itself, nor one whose text or evidence is on a
protected topic: a member's Bypass note that went to an admin is no evidence for a rule by night), edits must keep
every identifier, a conflict is written into the rules only between rules prism wrote (one naming a person's rule
stays in the night's report), and a
night that would shrink the rules by more than 30% is refused. It changes by itself only rules prism wrote (merged or
added by dreaming, and not reworded by a person since: a person's rewording makes the rule theirs, whether in the learnings chat, by hand on the Learnings page or in an import they edited before applying: `markPersonEdits`) that aren't about security or data: an edit, merge or retirement of a rule a person wrote, or of a
protected one, or an edit or merge whose new text is on a protected topic, that passes those checks goes to an admin in the learnings chat instead (a merge as an edit of the
first rule and the removal of the others, each kept or discarded on its own). A merge's run is listed under what ran
since the night, not as the switch's last run.

**Refresh repo summaries** keeps each repository's description (what lives there, its parts, what it exposes and
calls; reviews read its one-line summary) current when merges are too small to refresh it on their own. A description
is re-read when the main branch moved past the commit it describes and it is more than 7 days old; never before an
admin's first Index now, at most once in 12 hours, never over the monthly budget, and only while "Keep the index up to
date" is on for the repository. prism checks every file and folder the model cites and drops what isn't on the main
branch; a description with no summary, or none of whose paths exist, is refused and the old one stays. Once a week it
also rebuilds the code graph whole while the graph stays partial. A summary someone typed in Settings → Repositories
(or edited outside prism) is locked: indexing updates the rest of the description but keeps it, and dreaming asks in
the learnings chat whether prism's new summary should replace it. Clear it to let prism write it again. The report
lists what was refreshed and why, what changed (summary, modules, interfaces, calls), what was refused, and the cost.

Every change keeps a backup (the newest 50), retired rules go to an archive, and the Learnings page has preview, apply
and **Undo**. Undo names what it restores (dreaming or an import), writes "Undone &lt;when&gt;" in the archive, and
marks the dreaming report as no longer applied.

**Share learnings across repos** reads every learning prism knows: each repository's own rules, each listed
repository's committed `.github/prism/learnings.md`, and the team's learnings. Go finds the same learning in two or
more repositories (the same words, or most of the meaningful words with the same backticked names and the same "do" or
"don't") and asks once, listing the repositories: keep it in the team's learnings, which every repository's reviews
read, and remove the copies. A public repository's reviews leave out a moved learning when any repository it came from
(every repository whose copy was in the group, a committed file's too, since the kept wording may be any of theirs)
is private, or GitHub won't say (`teamRulesForAudience`, as related repositories are left out): its wording can name a
private repository's code. Two learnings in different repositories that name the same things but give opposite advice
are candidates for a conflict: at night the model confirms or rejects each one and words it, within the budgets (a
pair is paid for once, until one of its texts changes), and Go refuses an answer about a pair it didn't ask about, one
without a reason, or one naming what neither learning names. On every merge the merged repository's learnings are
compared at once with every other repository's and the team's (only those: the night compares all of them with each
other), without a model: repeated ones and the clearest conflicts are asked about right away, the rest
tonight. Keeping a move adds the learning to the team's learnings and removes the local copies, each with a backup:
Undo on each repository's Learnings page, and `POST /api/learnings/team/restore` for the team's. Keeping a conflict
marks both learnings as conflicting, which reviews see; a public repository's mark names neither the other repository
nor its rule when that one is private or GitHub won't say ("conflicts with a learning in another repository"), since
reviews of public pull requests read it (`crossRepoTextAllowed`). Copies in a committed file are never changed by prism.

These decisions feed back into later reviews of the repo:
- If a category has at least 8 decisions and you post fewer than 15% of them, its findings are no longer preselected.
  High-severity security, bug and data findings are exempt.
- If you post more than 60% of a category, its findings rank higher.
- A new finding that resembles 2 or more past dismissals in the same category is skipped without verification
  (except security and data findings and high-severity bugs, which are always verified: dismissals and bypasses
  can't teach prism to stop checking them).
- `GET /api/stats?repo=owner/name` shows the per-category rates (without `repo`, every repository's).

Re-reviews continue from the last review, never from zero:
- If only the base moved (a rebase or a merge of the base branch), the earlier result is copied with no model call.
- After a push of new commits, the reviewer is told what changed since the last review. Verdicts carry over for
  findings whose lines did not change. The review page says "Continued from review X: N files changed since abc1234".
- After a force-push or a rebase that changed the patch, prism compares the change file by file. A file whose change
  is the same keeps its findings (lines moved), their verdicts and what you did with them; only changed and new files
  are reviewed; findings in files no longer in the PR drop out, and the review lists them.
- Review latest code with no new commits starts nothing: it offers **Re-check findings only** (only the verifier runs, over the
  last review's findings, with the current model and prompts) or **Review again from scratch** (a full review).
  Automatic reviews never review a commit prism already reviewed; `@<your app> review` there answers "already reviewed at
  this commit" with the link.
- After a provider, model or prompt change, only what changed is reviewed and the carried findings are verified again with the
  new engine instead of keeping their old verdicts.
- A failed or stopped review has **Resume**: what it finished (review shards, verdicts, the explainer) is kept and only
  the rest runs. A review cut off by a restart resumes by itself once.
- Carried findings keep their posted state: a comment already on GitHub is never posted twice.
