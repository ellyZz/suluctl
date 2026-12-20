#!/bin/sh
# Every rule lives in `suluctl hook stop`. This file only covers what the command
# cannot: that it is missing, or too old to have the check.
case "$1" in
start)
  # Say it once per session, and only where there is something to check.
  [ -d "${CLAUDE_PROJECT_DIR:-.}/openspec/specs" ] || [ -n "$SULUCTL_VERIFY_ARGS" ] || exit 0
  if ! command -v suluctl >/dev/null 2>&1; then
    echo '{"systemMessage":"suluctl is not installed, so requirements are not checked before the agent finishes. To install it: https://github.com/ellyZz/suluctl#install"}'
  elif ! suluctl help 2>&1 | grep -q 'hook stop'; then
    echo '{"systemMessage":"This version of suluctl is too old to check requirements before the agent finishes. To update it: https://github.com/ellyZz/suluctl#install"}'
  fi
  ;;
stop)
  # Exit code 2 would keep the agent working, so a missing or old command must end in 0.
  command -v suluctl >/dev/null 2>&1 && suluctl hook stop 2>/dev/null
  ;;
esac
exit 0
