# sp-golang-sdk

The official Go SDK for Signal Plait: data file uploads and woven exports through the customer API, with OAuth token exchange, refresh and retries handled for the caller.

<!-- shared:common v1 2026-12-17 · source: mad-api/docs/agents/common.md · change it there first, then copy to every repo -->
## Working rules (all repos)
- Stop and ask only when you can't continue without me, or before anything destructive: deleting data, force-pushing, or changing anything outside this repository.
- When something is unclear, ask rather than guess. Put the options to me with a recommendation, and don't decide yourself unless only one outcome is good.
- Follow the repository's standards, set out in its `coding-standards` skill. Load it before writing or reviewing code, and require it in every worker's brief.
- Run the `code-review` and `security-review` skills on every PR before merging it, and again after merging, at the level the repo's `coding-standards` names (the skill's default where it names none). Fix forward whatever they find.
- Never commit on main. Branch first (from the base the repo names). A direct commit or push to main needs my OK for that specific change.
- No Co-Authored-By lines in commits or PR bodies. Commit messages stay under 50 words.
- Never stash, reset or switch the branch of another session's checkout. Run `ListAgents` before touching a shared checkout. A main checkout can't be locked, so never switch its branch while another session works in it.

## Worktrees: claim, then clean up
Parallel sessions work in their own worktrees. Once its work has shipped, a worktree nobody needs is removed.
- **Where.** Beside the repo (`../<repo>-<topic>`) or in the worktree root the repo names in its "This repo" section. Never in `/tmp`: a reboot wipes it.
- **Claim while you work.** `git worktree lock --reason "<session name>: <topic>" <path>` as soon as you create it. Unlock it when your PR has shipped or is abandoned.
- **Clean up your own.** Once your work has shipped, unlock and `git worktree remove` your worktree, unless the release still needs it.
- **Sweep after every release.** Once a release is live and checked, the releasing session runs `scripts/dev/worktree-cleanup.sh` (dry run), posts the list to the repo's live sessions, waits 15 minutes for claims, then runs it with `--apply`.
  It removes a worktree folder only when all of these hold:
  - its HEAD is in `origin/main`, or it is the head commit of a merged PR whose merge has reached `origin/main` (squash merges, release branches);
  - nothing is modified or untracked;
  - it isn't locked, no running process has it as its working directory, and it hasn't been used in the last 24 hours.
  Everything else is listed as KEEP (open work, locked, in use, not yet in main) or ASK (dirty, commits after the merge, a gone folder whose commit is on no ref). Ask me about every ASK. Never pass `--force`.
- The sweep never deletes a branch, never runs `git worktree prune`, only touches the repo it runs in, and never touches the main checkout.
<!-- shared:end -->

<!-- shared:go v1 2026-12-17 · source: mad-api/docs/agents/go.md -->
## Go development
- `coding-standards` (see Working rules): its `SKILL.md` is the same in every Go repo. `REPO.md` beside it holds this repo's own rules and wins where they differ.
- Mocks come from mockery, never written by hand. Regenerate and commit them with any new interface.
- Run `govulncheck` before opening a PR and fix what it finds.
- An out-of-date dependency: stop and suggest a task to update it.
<!-- shared:end -->

## This repo
- **Worktrees:** beside the repo, `../sp-golang-sdk-<topic>`.
- **Public API:** the exported API is what customers build against. A breaking change to an exported name or behaviour needs Andrei's OK and a version bump. The README examples must keep compiling.
- **API source:** routes and fields follow mad-api's customer API. Check them there rather than guess.
