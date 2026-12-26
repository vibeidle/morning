#!/usr/bin/env bash
# Shared by the test entry points; callers own EXIT/INT/TERM cleanup.

candidate_lock_init() {
  local common
  common="$(git rev-parse --git-common-dir)" || return 1
  common="$(cd "$common" && pwd -P)" || return 1
  CANDIDATE_LOCK_DIR="$common/morning-candidate.lock"
  CANDIDATE_LOCK_OWNED=0
}

candidate_lock_wait() {
  local target_worktree="${1:-}" next_notice=0 holder pid recorded_pid worktree started live blocking
  while [ -d "$CANDIDATE_LOCK_DIR" ]; do
    live=0
    blocking=0
    for holder in "$CANDIDATE_LOCK_DIR"/*; do
      [ -d "$holder" ] || continue
      pid="${holder##*/}"
      case "$pid" in ''|*[!0-9]*|0) return 1 ;; esac
      if ! kill -0 "$pid" 2>/dev/null; then
        printf 'candidate lock: reclaiming stale PID=%s\n' "$pid" >&2
        # Work inside this generation; another reaper cannot unlink a new owner.
        (cd "$holder" 2>/dev/null && rm -f owner && rmdir "$holder") 2>/dev/null || true
        continue
      fi
      live=1
      if [ "${MORNING_CANDIDATE_LOCK_DIR:-}" = "$CANDIDATE_LOCK_DIR" ] &&
        [ "${MORNING_CANDIDATE_LOCK_PID:-}" = "$pid" ]; then
        return 0
      fi
      worktree=initializing started=unknown
      if [ -f "$holder/owner" ]; then
        { IFS= read -r recorded_pid; IFS= read -r worktree; IFS= read -r started; } < "$holder/owner" || true
      fi
      if [ -n "$target_worktree" ] && [ -n "$worktree" ] && [ "$worktree" != initializing ] &&
        [ "$worktree" != "$target_worktree" ]; then
        continue
      fi
      blocking=1
      if [ "$SECONDS" -ge "$next_notice" ]; then
        printf 'candidate lock: waiting for worktree=%s PID=%s started=%s\n' "$worktree" "$pid" "$started" >&2
        next_notice=$((SECONDS + 30))
      fi
    done
    if [ "$live" -eq 0 ] && rmdir "$CANDIDATE_LOCK_DIR" 2>/dev/null; then continue; fi
    if [ -n "$target_worktree" ] && [ "$live" -eq 1 ] && [ "$blocking" -eq 0 ]; then return 0; fi
    [ -d "$CANDIDATE_LOCK_DIR" ] || break
    sleep 1
  done
}

candidate_lock_acquire() {
  # Candidates never inherit ownership; only their nested dev/E2E may bypass it.
  unset MORNING_CANDIDATE_LOCK_DIR MORNING_CANDIDATE_LOCK_PID
  while :; do
    CANDIDATE_LOCK_OWNED=1
    if mkdir "$CANDIDATE_LOCK_DIR" 2>/dev/null; then
      # PID in the path makes SIGKILL during metadata publication recoverable.
      if mkdir "$CANDIDATE_LOCK_DIR/$$" 2>/dev/null ||
        (cd "${CANDIDATE_LOCK_DIR%/*}" && mkdir -p "${CANDIDATE_LOCK_DIR##*/}/$$") 2>/dev/null; then
        set -- "$CANDIDATE_LOCK_DIR"/*
        # An empty initialization may have been reaped and recreated meanwhile.
        # Register before checking: only a sole live claim may start any work.
        if [ "$#" -eq 1 ] && [ "$1" = "$CANDIDATE_LOCK_DIR/$$" ]; then
          printf '%s\n%s\n%s\n' "$$" "$ROOT" "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" > "$1/owner" || return 1
          export MORNING_CANDIDATE_LOCK_DIR="$CANDIDATE_LOCK_DIR" MORNING_CANDIDATE_LOCK_PID="$$"
          return 0
        fi
        candidate_lock_release
        CANDIDATE_LOCK_OWNED=0
      else
        printf 'candidate lock: cannot publish owner in %s\n' "$CANDIDATE_LOCK_DIR" >&2
        return 1
      fi
    elif [ ! -d "$CANDIDATE_LOCK_DIR" ]; then
      # A normal release may follow failed mkdir; retry without recreating Git's parent.
      if ! (cd "${CANDIDATE_LOCK_DIR%/*}" && mkdir -p "${CANDIDATE_LOCK_DIR##*/}") 2>/dev/null; then
        printf 'candidate lock: cannot create %s\n' "$CANDIDATE_LOCK_DIR" >&2
        return 1
      fi
    fi
    candidate_lock_wait || return 1
  done
}

candidate_lock_release() (
  [ "${CANDIDATE_LOCK_OWNED:-0}" -eq 1 ] || exit 0
  if cd "$CANDIDATE_LOCK_DIR/$$" 2>/dev/null; then
    rm -f owner
    rmdir "$CANDIDATE_LOCK_DIR/$$" 2>/dev/null || true
  fi
  rmdir "$CANDIDATE_LOCK_DIR" 2>/dev/null || true
)
