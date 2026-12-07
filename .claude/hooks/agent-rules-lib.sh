#!/usr/bin/env bash
# agent-rules v3 — shared functions for session-start.sh and stop-check.sh (DESIGN §5.2)
# Loaded via "source". Compatible with bash 3.2.

# Directory for session data (per worktree, unversioned, not touched by hooks)
ar_state_dir() {
  local gd
  gd="$(git rev-parse --absolute-git-dir 2>/dev/null)" || return 1
  printf '%s/agent-rules/session\n' "$gd"
}

ar_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum | cut -d' ' -f1
  else shasum -a 256 | cut -d' ' -f1; fi
}

# Content hash of the working tree against <base-commit>, excluding PLAN.md, PROGRESS.md and tmp/.
# Covers committed, staged and unstaged changes as well as untracked files.
ar_content_hash() {
  local base="$1" f root
  root="$(git rev-parse --show-toplevel)" || return 1
  {
    git -C "$root" diff --binary "$base" -- . ':(exclude)PLAN.md' ':(exclude)PROGRESS.md' ':(exclude)tmp'
    git -C "$root" ls-files --others --exclude-standard -z -- . \
        ':(exclude)PLAN.md' ':(exclude)PROGRESS.md' ':(exclude)tmp' |
      while IFS= read -r -d '' f; do
        printf 'U %s\n' "$f"
        [ -f "$root/$f" ] && cat "$root/$f"
      done
  } | ar_sha256
}

ar_json_field() {  # ar_json_field <json> <jq-filter>
  printf '%s' "$1" | jq -r "$2" 2>/dev/null
}

# The plugin hook steps back when the same hooks were placed in the project by install.sh and
# are registered in .claude/settings.json (no double runs).
ar_plugin_shadowed() {
  [ -n "${CLAUDE_PLUGIN_ROOT:-}" ] || return 1
  case "$(cd "$(dirname "${BASH_SOURCE[1]:-$0}")" && pwd)" in "$CLAUDE_PLUGIN_ROOT"*) ;; *) return 1 ;; esac
  local root; root="${CLAUDE_PROJECT_DIR:-$(git rev-parse --show-toplevel 2>/dev/null || pwd)}"
  [ -f "$root/.claude/hooks/agent-rules-stop-check.sh" ] &&
    grep -q 'agent-rules-stop-check.sh' "$root/.claude/settings.json" 2>/dev/null
}
