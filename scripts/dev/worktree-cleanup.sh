#!/usr/bin/env bash
# Remove worktrees whose work has shipped. Dry run by default; --apply removes.
# Rule: AGENTS.md "Worktrees: claim, then clean up". Same file in every repo (source: mad-api).
# It removes worktree folders only. It never deletes a branch and never runs `git worktree prune`.
set -euo pipefail
apply=0; [[ "${1:-}" == "--apply" ]] && apply=1
main=$(cd "$(git rev-parse --path-format=absolute --git-common-dir)/.." && pwd -P)
git -C "$main" fetch --prune --quiet origin
base=$(git -C "$main" symbolic-ref --short refs/remotes/origin/HEAD 2>/dev/null || echo origin/main)
cwds=$(lsof -d cwd -Fn 2>/dev/null | sed -n 's/^n//p' | sort -u || true)

# A worktree created or used in the last 24 hours is never removed: its owner may not have locked it yet.
recent() {
  local gd; gd=$(git -C "$1" rev-parse --absolute-git-dir)
  [[ -n "$(find "$gd" -maxdepth 1 \( -name index -o -name HEAD -o -name ORIG_HEAD \) -mtime -1 2>/dev/null)" ]]
}
in_use() { grep -qxF "$1" <<<"$cwds" || grep -qF "$1/" <<<"$cwds"; }
# Merged PRs from a branch, one per line: "<head oid> <base branch> <merge commit oid>". Empty without gh.
merged_prs() {
  command -v gh >/dev/null || return 0
  (cd "$main" && gh pr list --state merged --head "$1" --json headRefOid,baseRefName,mergeCommit \
     -q '.[] | "\(.headRefOid) \(.baseRefName) \(.mergeCommit.oid // "")"' 2>/dev/null) || true
}

removed=0
# Fields are separated by \x1f, not a tab: tabs are IFS whitespace and would collapse an empty field.
while IFS=$'\x1f' read -r path branch locked; do
  [[ -z "$path" || "$path" == "$main" ]] && continue
  if [[ ! -d "$path" ]]; then   # record of a removed folder: never pruned here
    rec=$(git -C "$main" worktree list --porcelain | awk -v p="$path" '$0=="worktree "p{f=1} f&&/^HEAD /{print $2; exit}')
    if [[ -n "$rec" && -z "$(git -C "$main" for-each-ref --contains "$rec" --count=1)" ]]; then
      echo "ASK     $path  (folder gone; HEAD $rec is on no ref: give it one before any prune)"
    else echo "KEEP    $path  (folder gone; record left in place)"; fi
    continue
  fi
  if [[ -n "$locked" ]]; then echo "KEEP    $path  (locked: $locked)"; continue; fi
  if in_use "$path"; then echo "KEEP    $path  (in use)"; continue; fi
  if recent "$path"; then echo "KEEP    $path  (used in the last 24 h)"; continue; fi
  if [[ -n "$(git -C "$path" status --porcelain)" ]]; then echo "ASK     $path  (modified or untracked files)"; continue; fi
  head=$(git -C "$path" rev-parse HEAD); ok=""; prs=""; why=""
  [[ -n "$branch" ]] && prs=$(merged_prs "$branch")
  if git -C "$main" merge-base --is-ancestor "$head" "$base"; then ok=1
  elif [[ -n "$prs" ]]; then
    # Squash merge: shipped only if this exact HEAD was merged into the default branch,
    # or into a release branch whose merge commit has reached the default branch.
    while read -r oid prbase merge; do
      [[ "$oid" == "$head" ]] || continue
      if [[ "$prbase" == "${base#origin/}" ]] || { [[ -n "$merge" ]] && git -C "$main" merge-base --is-ancestor "$merge" "$base" 2>/dev/null; }; then
        ok=1; break
      fi
      why="merged into $prbase, not yet in ${base#origin/}"
    done <<<"$prs"
    if [[ -z "$ok" && -n "$why" ]]; then echo "KEEP    $path  ($why)"; continue; fi
    if [[ -z "$ok" ]]; then echo "ASK     $path  (commits after the merged PR)"; continue; fi
  else echo "KEEP    $path  (not shipped)"; continue; fi
  echo "REMOVE  $path  ${branch:-(detached)}"
  if (( apply )); then
    # refuses anything dirty or locked; the branch stays. A failure is reported and the sweep goes on.
    if git -C "$main" worktree remove "$path"; then removed=$((removed + 1)); else echo "FAILED  $path  (left in place)"; fi
  fi
done < <(git -C "$main" worktree list --porcelain | awk '
  /^worktree /{p=substr($0,10); b=""; l=""}
  /^branch /{b=$2; sub("refs/heads/","",b)}
  /^locked/{l=substr($0,8); if(l=="")l="yes"}
  /^$/{print p"\037"b"\037"l; p=""}
  END{if(p!="")print p"\037"b"\037"l}')

if (( apply )); then echo "Removed $removed worktree(s). Branches were kept."
else echo "Dry run. Re-run with --apply to remove the REMOVE rows."; fi
