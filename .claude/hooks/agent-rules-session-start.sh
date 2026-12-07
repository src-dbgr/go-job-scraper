#!/usr/bin/env bash
# agent-rules v3 — SessionStart and SubagentStart hook (DESIGN §5.2, §8)
#
#   session-start.sh                    Source "startup": remember HEAD and content hash (for stop-check).
#   session-start.sh --inject-core      Plugin: also print the core as context (startup, clear,
#                                       compact) when the project AGENTS.md does not contain its
#                                       current version or Claude Code does not load it.
#   session-start.sh --inject-subagent  Plugin, SubagentStart: "Never", "Only when ordered" and
#                                       "Sub-agents" as additionalContext for the sub-agent.
# Errors here never hold anything up: exit 0 in every case.

set -u
here="$(cd "$(dirname "$0")" && pwd)"
mode="${1:-}"
# shellcheck source=agent-rules-lib.sh
. "$here/agent-rules-lib.sh" || exit 0

input="$(cat)"
core="$here/../core/CORE.md"
root="${CLAUDE_PROJECT_DIR:-$(git rev-parse --show-toplevel 2>/dev/null || pwd)}"

# Read a field without jq (simple string fields only)
field() { printf '%s' "$input" | sed -n "s/.*\"$1\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" | head -1; }

# Does the project AGENTS.md contain the core in exactly this version, and does Claude Code load it?
core_current_in_project() {
  local a="$root/AGENTS.md" block
  [ -f "$a" ] && [ -f "$core" ] || return 1
  block="$(awk '/agent-rules:core:begin/{f=1;next} /agent-rules:core:end/{f=0} f' "$a")"
  [ "$block" = "$(cat "$core")" ] || return 1
  if [ -f "$root/CLAUDE.md" ] || [ -f "$root/CLAUDE.local.md" ]; then
    grep -qxF '@AGENTS.md' "$root/CLAUDE.md" 2>/dev/null || return 1
  fi
  return 0
}

case "$mode" in
  --inject-subagent)
    command -v jq >/dev/null 2>&1 || exit 0
    [ -f "$core" ] || exit 0
    ctx="$(awk '/^## Never$/{f=1} /^## Project knowledge$/{f=0} f' "$core")"
    jq -n --arg c "Rules of this project (agent-rules v3, excerpt for sub-agents; takes precedence over an
older core block in AGENTS.md). Step 5 means here: after each change run your check command and
fix it if red, at most three attempts. Step 8 means: final report — the main agent does that.

$ctx" '{hookSpecificOutput:{hookEventName:"SubagentStart", additionalContext:$c}}'
    exit 0 ;;
  --inject-core)
    src="$(field source)"; src="${src:-startup}"
    case "$src" in
      startup|clear|compact)
        if [ -f "$core" ] && ! core_current_in_project; then
          printf 'agent-rules v3 — core (takes precedence over an older core block in AGENTS.md):\n\n'
          cat "$core"
        fi ;;
    esac ;;
esac

# Start record for stop-check.sh: always new on startup; for other sources (e.g. clear with a
# new session_id) only when none exists yet for this session.
sid="$(field session_id | tr -cd 'A-Za-z0-9_.-')"
[ -n "$sid" ] || exit 0
git rev-parse --verify -q HEAD >/dev/null 2>&1 || exit 0
dir="$(ar_state_dir)" || exit 0
mkdir -p "$dir" || exit 0
src_now="$(field source)"
if [ -n "$src_now" ] && [ "$src_now" != "startup" ] && [ -f "$dir/$sid" ]; then exit 0; fi
head="$(git rev-parse HEAD)"
hash="$(ar_content_hash "$head")" || exit 0
printf '%s\n%s\n' "$head" "$hash" > "$dir/$sid" 2>/dev/null || true
exit 0
