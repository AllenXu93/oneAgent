#!/usr/bin/env bash
# Checks oneagent against real agent CLIs on this machine. Each engine runs a few very
# short turns without approvals in a new temporary directory, which uses model quota.
#
#   scripts/smoke.sh claude codex agy        # default model for each
#   ONEAGENT_BIN=./oneagent MODEL=haiku scripts/smoke.sh claude
#
# If ONEAGENT_DATABASE_URL is set, it also collects into that database, which uploads
# every agent CLI session on this machine under the machine name smoke-<hostname>.
set -u
BIN=${ONEAGENT_BIN:-./oneagent}
BIN=$(cd "$(dirname "$BIN")" && pwd)/$(basename "$BIN")
[ -x "$BIN" ] || { echo "build it first: go build -o oneagent ./cmd/oneagent"; exit 2; }
[ $# -gt 0 ] || { echo "usage: $0 claude|codex|agy ..."; exit 2; }

WORK=$(mktemp -d "${TMPDIR:-/tmp}/oa.XXXXXX")
STATE=$WORK/state
DIR=$WORK/work
mkdir -p "$DIR"
FAILED=0
DAEMON=
cleanup() {
  [ -n "$DAEMON" ] && kill "$DAEMON" 2>/dev/null
  echo "state kept for inspection: $WORK"
}
trap cleanup EXIT

ok() { printf '  ok    %s\n' "$1"; }
bad() { printf '  FAIL  %s\n' "$1"; FAILED=$((FAILED + 1)); }
oa() { "$BIN" "$1" --state-dir "$STATE" --json "${@:2}"; }
sess() { "$BIN" session "$1" --state-dir "$STATE" --json "${@:2}"; }
field() { sed -n 's/.*"'"$2"'":\("\{0,1\}\)\([^",}]*\)\1[,}].*/\2/p' <<<"$1" | head -1; }

# wait_for ID STATUS... prints the status reached, or fails after 3 minutes.
wait_for() {
  local id=$1 status i
  shift
  for i in $(seq 1 180); do
    status=$(field "$(sess show "$id")" status)
    for want in "$@"; do
      [ "$status" = "$want" ] && { echo "$status"; return 0; }
    done
    sleep 1
  done
  echo "$status"
  return 1
}

check_engine() {
  local engine=$1 model_flag=() out id status native
  echo "== $engine"
  command -v "$engine" >/dev/null || { bad "$engine is not on PATH"; return; }
  "$engine" --version 2>&1 | head -1 | sed 's/^/  version: /'
  [ -n "${MODEL:-}" ] && model_flag=(--model "$MODEL")

  out=$(oa new --json --engine "$engine" --cwd "$DIR" --effort low "${model_flag[@]+"${model_flag[@]}"}" -- \
    "Reply with exactly the word PONG. Do not use any tools.") || { bad "run: $out"; return; }
  id=$(field "$out" id)
  status=$(wait_for "$id" done failed)
  if [ "$status" != done ]; then
    bad "first turn ended as $status: $(field "$(sess show "$id")" error)"
    return
  fi
  ok "first turn finished"
  sess read "$id" | grep -q '"type":"assistant","text":"PONG' && ok "transcript has the reply" || bad "transcript has no PONG"
  native=$(field "$(sess show "$id")" native_id)
  [ -n "$native" ] && ok "native session id $native" || bad "no native session id"

  sess send "$id" "Reply with exactly the word SECOND. Do not use any tools." >/dev/null || bad "send"
  sleep 1
  status=$(wait_for "$id" done failed)
  if [ "$status" = done ] && sess read "$id" | grep -q '"type":"assistant","text":"SECOND'; then
    ok "send continued the conversation"
  else
    bad "second turn: status $status: $(field "$(sess show "$id")" error)"
  fi
  [ "$(field "$(sess show "$id")" native_id)" != "" ] || bad "lost native id after send"

  sess send "$id" "Run the shell command: sleep 20 && echo TAKEOVER-OK. Then reply with exactly the word FINISHED." >/dev/null
  local worker="" cli="" i info
  for i in $(seq 1 30); do
    info=$(sess show "$id")
    worker=$(field "$info" worker_pid)
    cli=$(sed -n 's/.*"proc":{"pid":\([0-9]*\).*/\1/p' <<<"$info")
    [ -n "$cli" ] && break
    sleep 1
  done
  if [ -z "$cli" ]; then
    bad "takeover: the CLI never started"
  else
    sleep 8
    kill -9 "$worker" 2>/dev/null
    sleep 1
    kill -0 "$cli" 2>/dev/null && ok "CLI survived a killed worker" || bad "CLI died with its worker"
    status=$(wait_for "$id" done failed)
    [ "$status" = done ] && ok "new worker finished the turn" || bad "after takeover: $status: $(field "$(sess show "$id")" error)"
    # The turn must be recorded once, or the replay wrote duplicates.
    local replies
    replies=$(sess read "$id" | grep -o '"type":"assistant","text":"FINISHED' | wc -l | tr -d ' ')
    [ "$replies" = 1 ] && ok "no duplicate events after takeover" || bad "FINISHED appears $replies times"
  fi

  out=$(oa new --json --engine "$engine" --cwd "$DIR" "${model_flag[@]+"${model_flag[@]}"}" -- \
    "Run the shell command: sleep 60. Then reply DONE.")
  id=$(field "$out" id)
  sleep 5
  status=$(field "$(sess stop "$id")" status)
  [ "$status" = stopped ] && ok "stop ended a running turn" || bad "stop: status $status"
}

for engine in "$@"; do
  check_engine "$engine"
done

if [ -n "${ONEAGENT_DATABASE_URL:-}" ]; then
  echo "== database"
  export ONEAGENT_MACHINE="smoke-$(hostname)"
  "$BIN" daemon --state-dir "$STATE" 2>>"$WORK/daemon.log" &
  DAEMON=$!
  sleep 20
  for engine in "$@"; do
    [ -n "$("$BIN" session list --remote --json --machine "$ONEAGENT_MACHINE" --limit 100000 | grep -o "\"engine\":\"$engine\"" | head -1)" ] \
      && ok "$engine sessions reached the database" || bad "no $engine sessions in the database; see $WORK/daemon.log"
  done
fi

echo
if [ "$FAILED" = 0 ]; then
  echo "PASS"
else
  echo "FAILED: $FAILED check(s)"
  exit 1
fi
