#!/usr/bin/env bash
# agent-rules v3 — guard-git.sh: Claude Code PreToolUse hook for Bash (DESIGN §5.3)
#
# Blocks before execution (exit 2, reason on stderr):
#   core "Never":               --no-verify / commit -n, redirecting core.hooksPath
#   core "Only when ordered": force push, push to protected branches, deleting a remote branch,
#                            branch -D, reset --hard, checkout -f / checkout -- ., restore .,
#                            clean -f, stash drop/clear
#
# Best effort: pattern check on the command text. Aliases, scripts, eval and the like are
# not detected (DESIGN §5.1). The git hooks in .githooks/ are more reliable.
# Compatible with bash 3.2 (macOS).

set -u
set -f   # no filename expansion while splitting the command

block() {
  printf 'agent-rules guard-git: %s\n' "$1" >&2
  printf 'See core, "Hooks and permissions": if the action was ordered, give the user the command; they run it themselves.\n' >&2
  exit 2
}
trap 'printf "agent-rules guard-git: internal error at line %s — blocked to be safe\n" "$LINENO" >&2; exit 2' ERR

input="$(cat)"

# The plugin hook steps back when the same check was placed in the project by install.sh (no double runs).
if [ -n "${CLAUDE_PLUGIN_ROOT:-}" ]; then
  case "$(cd "$(dirname "$0")" && pwd)" in
    "$CLAUDE_PLUGIN_ROOT"*)
      [ -f "${CLAUDE_PROJECT_DIR:-.}/.claude/hooks/agent-rules-guard-git.sh" ] &&
        grep -q 'agent-rules-guard-git.sh' "${CLAUDE_PROJECT_DIR:-.}/.claude/settings.json" 2>/dev/null && exit 0 ;;
  esac
fi

# --- read the command from the hook JSON ------------------------------------------------
extract() {
  if command -v jq >/dev/null 2>&1; then
    printf '%s' "$input" | jq -r 'if .tool_name == "Bash" then (.tool_input.command // "") else "" end'
  elif command -v python3 >/dev/null 2>&1; then
    printf '%s' "$input" | python3 -I -c 'import json,sys
d=json.load(sys.stdin)
print(d.get("tool_input",{}).get("command","") if d.get("tool_name")=="Bash" else "")'
  else
    # Last resort: check the raw text (more false alarms, never less protection).
    printf '%s' "$input"
  fi
}
cmd="$(extract)"
[ -z "$cmd" ] && exit 0

# --- working directory -------------------------------------------------------------------
# Claude Code may run this hook in the project root while the session works elsewhere,
# e.g. in a linked worktree. The input's "cwd" is where the command runs; `cd DIR` and
# `git -C DIR` in the command move it further (tracked per segment below).
input_cwd() {
  if command -v jq >/dev/null 2>&1; then
    printf '%s' "$input" | jq -r '.cwd // ""' 2>/dev/null || true
  elif command -v python3 >/dev/null 2>&1; then
    printf '%s' "$input" | python3 -I -c 'import json,sys
print(json.load(sys.stdin).get("cwd","") or "")' 2>/dev/null || true
  fi
}
wd="$(input_cwd)"
{ [ -n "$wd" ] && [ -d "$wd" ]; } || wd="$(pwd)"

# Resolve a cd/-C target against a base directory; prints nothing if it does not exist.
resolve_dir() {
  local base="$1" d="$2"
  case "$d" in
    "~") d="$HOME" ;;
    "~/"*) d="$HOME/${d#\~/}" ;;
    /*) ;;
    *) d="$base/$d" ;;
  esac
  if [ -d "$d" ]; then (cd "$d" 2>/dev/null && pwd) || true; fi
}

# --- protected branches ------------------------------------------------------------------
root="$(git -C "$wd" rev-parse --show-toplevel 2>/dev/null || true)"
PROTECTED=()
if [ -n "$root" ] && [ -f "$root/.agent-rules.json" ] && command -v jq >/dev/null 2>&1; then
  while IFS= read -r b; do [ -n "$b" ] && PROTECTED+=("$b"); done \
    < <(jq -r '(.protected_branches // ["main","master"])[]' "$root/.agent-rules.json")
fi
[ "${#PROTECTED[@]}" -eq 0 ] && PROTECTED=(main master)

is_protected() {
  local pat
  for pat in "${PROTECTED[@]}"; do
    # shellcheck disable=SC2053
    [[ "$1" == $pat ]] && return 0
  done
  return 1
}

# Branch checked out where the git command runs ($gitwd is set per segment).
current_branch() { [ -n "${gitwd:-}" ] && git -C "$gitwd" rev-parse --abbrev-ref HEAD 2>/dev/null || echo ""; }

# --- check each sub-command --------------------------------------------------------------
NL=$'\n'
segments="$cmd"
segments="${segments//&&/$NL}"; segments="${segments//||/$NL}"
segments="${segments//;/$NL}";  segments="${segments//|/$NL}"

check_segment() {
  local seg="$1"
  # Tokens (simple split on whitespace, quotes are removed)
  local -a t=()
  local w
  # Respect quotes (xargs); with unbalanced quotes fall back to a simple split on whitespace
  local toks
  # The shell's own printf prints every argument verbatim ("--" included) on Linux and macOS.
  if toks="$(printf '%s' "$seg" | xargs sh -c 'for a do printf "%s\n" "$a"; done' sh 2>/dev/null)"; then
    while IFS= read -r w; do t+=("$w"); done <<< "$toks"
  else
    for w in $seg; do t+=("$(printf '%s' "$w" | tr -d "\"'")"); done
  fi
  local n=${#t[@]} i=0
  # git must be in command position (preceded only by VAR=value, sudo, command, exec, env, time, nice);
  # this keeps text lines (e.g. from heredocs or commit messages) from being read as commands
  while [ $i -lt $n ]; do
    case "${t[$i]}" in
      *=*|sudo|command|exec|env|time|nice) i=$((i+1)) ;;
      *) break ;;
    esac
  done
  # `cd DIR` / `pushd DIR` moves the working directory for the following segments.
  # A target we cannot resolve (e.g. "$VAR") makes the directory unknown ("").
  if [ $i -lt $n ] && { [ "${t[$i]}" = "cd" ] || [ "${t[$i]}" = "pushd" ]; }; then
    local target="${t[$((i+1))]:-~}"
    if [ -z "$wd" ]; then :
    elif [ "$target" = "-" ]; then wd=""
    else wd="$(resolve_dir "$wd" "$target")"; fi
    return 0
  fi
  [ $i -lt $n ] && [ "${t[$i]##*/}" = "git" ] || return 0
  i=$((i+1))
  gitwd="$wd"
  # skip global options
  while [ $i -lt $n ]; do
    case "${t[$i]}" in
      -c) case "${t[$((i+1))]:-}" in
            [cC][oO][rR][eE].[hH][oO][oO][kK][sS][pP][aA][tT][hH]*) block "git -c core.hooksPath=… disables hooks (core, \"Never\")." ;;
          esac
          i=$((i+2)) ;;
      -C) [ -n "$gitwd" ] && gitwd="$(resolve_dir "$gitwd" "${t[$((i+1))]:-}")"
          i=$((i+2)) ;;
      --git-dir|--work-tree|--namespace) i=$((i+2)) ;;
      -*) i=$((i+1)) ;;
      *) break ;;
    esac
  done
  [ $i -ge $n ] && return 0
  local sub="${t[$i]}"; i=$((i+1))
  local -a a=()
  while [ $i -lt $n ]; do a+=("${t[$i]}"); i=$((i+1)); done
  local x

  case "$sub" in
    merge|am|rebase|cherry-pick|revert|push)
      for x in ${a[@]+"${a[@]}"}; do
        [ "$x" = "--no-verify" ] && block "git $sub --no-verify bypasses hooks (core, \"Never\")."
      done ;;
  esac

  case "$sub" in
    config)
      local hp=0 ro=0 wr=0 nonopt=0
      for x in ${a[@]+"${a[@]}"}; do
        case "$x" in
          [cC][oO][rR][eE].[hH][oO][oO][kK][sS][pP][aA][tT][hH]*) hp=1; nonopt=$((nonopt+1)) ;;
          --get|--get-all|--get-regexp|--list|-l|get|list) ro=1 ;;
          --unset|--unset-all|--add|--replace-all|--edit|-e|set|unset|edit) wr=1 ;;
          --*|-*) ;;
          *) nonopt=$((nonopt+1)) ;;
        esac
      done
      # Reading: --get… or only the key, without a value and without a writing option
      if [ $hp -eq 1 ] && { [ $wr -eq 1 ] || { [ $ro -eq 0 ] && [ $nonopt -ge 2 ]; }; }; then
        block "Changing core.hooksPath is not allowed (core, \"Never\")."
      fi ;;

    commit)
      local skip=0
      for x in ${a[@]+"${a[@]}"}; do
        if [ $skip -eq 1 ]; then skip=0; continue; fi
        case "$x" in
          --no-verify) block "git commit --no-verify bypasses hooks (core, \"Never\")." ;;
          -m|-F|-C|-c|--message|--file|--reuse-message|--reedit-message|--author|--date|--fixup|--squash|--trailer|--template|-t) skip=1 ;;
          --*) ;;
          -*)
            case "$x" in -u*) ;; -*n*) block "git commit -n bypasses hooks (core, \"Never\")." ;; esac
            case "$x" in *[mFCct]) skip=1 ;; esac ;;
        esac
      done ;;

    switch)
      for x in ${a[@]+"${a[@]}"}; do
        case "$x" in
          --discard-changes|-f|--force) block "git switch --discard-changes discards changes; only when ordered." ;;
        esac
      done ;;

    push)
      local -a refs=()
      local x2 remote_seen=0 all=0
      for x in ${a[@]+"${a[@]}"}; do
        case "$x" in
          -f|--force|--force-with-lease*|--force-if-includes|--mirror) block "Force push only when ordered (core, \"Only when ordered\")." ;;
          -d|--delete|--prune) block "Deleting remote branches only when ordered." ;;
          --all|--branches) all=1 ;;
          -*) case "$x" in -*f*) [ "${x:0:2}" != "--" ] && block "Force push only when ordered." ;; esac ;;
          *) if [ $remote_seen -eq 0 ]; then remote_seen=1; else refs+=("$x"); fi ;;
        esac
      done
      [ $all -eq 1 ] && block "git push --all includes protected branches."
      if [ -z "$gitwd" ]; then
        for x in "" ${refs[@]+"${refs[@]}"}; do
          if { [ -z "$x" ] && [ ${#refs[@]} -eq 0 ]; } || [ "${x##*:}" = "HEAD" ]; then
            block "Cannot tell which branch this push is on (directory unknown after cd/-C); push with an explicit branch, e.g. git push origin <branch>."
          fi
        done
      fi
      if [ ${#refs[@]} -eq 0 ]; then
        x2="$(current_branch)"
        [ -n "$x2" ] && is_protected "$x2" && block "Push to protected branch \"$x2\" only when ordered."
      fi
      for x in ${refs[@]+"${refs[@]}"}; do
        case "$x" in
          +*) block "Push with +refspec is a force push." ;;
          :*) block "Push with :refspec deletes a remote branch." ;;
        esac
        x2="${x##*:}"; x2="${x2#refs/heads/}"
        [ "$x2" = "HEAD" ] && x2="$(current_branch)"
        is_protected "$x2" && block "Push to protected branch \"$x2\" only when ordered."
      done ;;

    branch)
      local del=0 force=0
      for x in ${a[@]+"${a[@]}"}; do
        case "$x" in
          -D) block "git branch -D only when ordered." ;;
          --delete) del=1 ;;
          --force) force=1 ;;
          --*) ;;
          -*) case "$x" in *d*) del=1 ;; esac; case "$x" in *f*) force=1 ;; esac ;;
        esac
      done
      [ $del -eq 1 ] && [ $force -eq 1 ] && block "Force-deleting a branch only when ordered." ;;

    reset)
      for x in ${a[@]+"${a[@]}"}; do
        [ "$x" = "--hard" ] && block "git reset --hard only when ordered."
      done ;;

    checkout)
      local dd=0
      for x in ${a[@]+"${a[@]}"}; do
        case "$x" in
          -f|--force) block "git checkout -f discards changes; only when ordered." ;;
          --) dd=1 ;;
          .|:/|'*'|./) [ $dd -eq 1 ] || [ ${#a[@]} -eq 1 ] && block "Wholesale git checkout discards changes; only when ordered." ;;
        esac
      done ;;

    restore)
      local staged=0 worktree=0 broad=0
      for x in ${a[@]+"${a[@]}"}; do
        case "$x" in
          -S|--staged) staged=1 ;;
          -W|--worktree) worktree=1 ;;
          .|:/|'*'|./) broad=1 ;;
        esac
      done
      if [ $broad -eq 1 ] && { [ $staged -eq 0 ] || [ $worktree -eq 1 ]; }; then
        block "Wholesale git restore discards changes; only when ordered."
      fi ;;

    clean)
      for x in ${a[@]+"${a[@]}"}; do
        case "$x" in
          --force) block "git clean -f only when ordered." ;;
          --*) ;;
          -*f*) block "git clean -f only when ordered." ;;
        esac
      done ;;

    stash)
      case "${a[0]:-}" in
        drop|clear) block "git stash ${a[0]} only when ordered." ;;
      esac ;;
  esac
  return 0
}

while IFS= read -r seg; do
  [ -n "$seg" ] && check_segment "$seg"
done <<EOF
$segments
EOF

exit 0
