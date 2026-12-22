#!/usr/bin/env bash
set -euo pipefail

# End-to-end smoke test for knit's overlay lifecycle (preview/keep/undo),
# Unix daemon socket, and crash-loop watchdog auto-recovery.
#
# By default this runs in completely isolated temporary XDG directories with a
# stub `qs` process so it never touches your real ~/.local/share/knit,
# ~/.local/state/knit, or running desktop bar.
#
# Pass `--live` to additionally run a live Wayland/Quickshell smoke check
# against `./shell` (temporarily stopping/restoring quickshell.service).

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LIVE_MODE=0
if [[ "${1:-}" == "--live" ]]; then
  LIVE_MODE=1
elif [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  echo "Usage: $0 [--live]"
  exit 0
elif [[ -n "${1:-}" ]]; then
  echo "Unknown argument: $1" >&2
  exit 2
fi

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/ks.XXXXXX")"
SUP_PID=""
WATCH_PID=""
SERVICE_WAS_ACTIVE=0

cleanup() {
  local rc=$?
  trap '' INT TERM
  if [[ -n "$WATCH_PID" ]]; then
    kill "$WATCH_PID" 2>/dev/null || true
    wait "$WATCH_PID" 2>/dev/null || true
  fi
  if [[ -n "$SUP_PID" ]]; then
    kill -TERM "$SUP_PID" 2>/dev/null || true
    wait "$SUP_PID" 2>/dev/null || true
  fi
  if [[ "$SERVICE_WAS_ACTIVE" -eq 1 ]]; then
    systemctl --user start quickshell.service 2>/dev/null || true
  fi
  rm -rf "$TMP_ROOT"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

log() {
  printf '[smoke] %s\n' "$*"
}

fail() {
  printf '[smoke] FAIL: %s\n' "$*" >&2
  exit 1
}

if [[ -n "${KNIT_BIN:-}" ]]; then
  KNIT="$KNIT_BIN"
else
  KNIT="$TMP_ROOT/knit"
  log "Building knit CLI..."
  go -C "$REPO_ROOT/runtime" build -o "$KNIT" ./cmd/knit
fi

# Query or send an NDJSON command to knit.sock and print matching response JSON.
sock_cmd() {
  local sock="$1"
  local cmd_json="$2"
  local want_type="$3"
  python3 - "$sock" "$cmd_json" "$want_type" <<'PY'
import json, socket, sys, time

sock_path, cmd_json, want_type = sys.argv[1], sys.argv[2], sys.argv[3]
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.settimeout(5.0)
s.connect(sock_path)
f = s.makefile("rwb", buffering=0)

def read_ev():
    line = f.readline()
    if not line:
        raise RuntimeError("EOF from daemon socket")
    return json.loads(line.decode("utf-8"))

# Consume initial state snapshot sent on connect.
initial = read_ev()
if cmd_json == "INITIAL":
    print(json.dumps(initial))
    sys.exit(0)

f.write((cmd_json + "\n").encode("utf-8"))
deadline = time.time() + 5.0
while time.time() < deadline:
    ev = read_ev()
    if ev.get("type") == want_type:
        print(json.dumps(ev))
        sys.exit(0)
    if ev.get("type") == "error":
        raise RuntimeError(f"daemon error: {ev.get('error')}")
raise RuntimeError(f"timed out waiting for event type {want_type!r}")
PY
}

wait_for_socket() {
  local sock="$1"
  local i
  for i in $(seq 1 50); do
    if [[ -S "$sock" ]]; then
      return 0
    fi
    sleep 0.1
  done
  fail "timed out waiting for socket $sock"
}

assert_json() {
  local json_str="$1"
  local expr="$2"
  local desc="$3"
  python3 - "$json_str" "$expr" "$desc" <<'PY'
import json, sys
data = json.loads(sys.argv[1])
expr, desc = sys.argv[2], sys.argv[3]
if not eval(expr, {"__builtins__": {}}, {"d": data}):
    sys.stderr.write(f"[smoke] assertion failed ({desc}): {data}\n")
    sys.exit(1)
PY
}

# =============================================================================
# Suite 1: Isolated Overlay Preview / Undo / Keep via CLI + Real Daemon Socket
# =============================================================================
log "=== Suite 1: Overlay preview / undo / keep (CLI + knit.sock) ==="
S1="$TMP_ROOT/suite1"
mkdir -p "$S1/config" "$S1/data" "$S1/state" "$S1/run" "$S1/bin"
chmod 700 "$S1/run"

cat >"$S1/bin/qs" <<'EOF'
#!/usr/bin/env bash
for a in "$@"; do
  [[ "$a" == "ipc" ]] && exit 0
done
trap 'exit 0' TERM INT
while true; do sleep 0.2; done
EOF
chmod +x "$S1/bin/qs"

env -u HYPRLAND_INSTANCE_SIGNATURE -u QUICKSHELL_CONFIG \
  PATH="$S1/bin:$PATH" \
  XDG_CONFIG_HOME="$S1/config" \
  XDG_DATA_HOME="$S1/data" \
  XDG_STATE_HOME="$S1/state" \
  XDG_RUNTIME_DIR="$S1/run" \
  "$KNIT" run >"$S1/supervisor.log" 2>&1 &
SUP_PID=$!

SOCK="$S1/run/knit/knit.sock"
wait_for_socket "$SOCK"

INIT_STATE="$(sock_cmd "$SOCK" INITIAL state)"
assert_json "$INIT_STATE" "not d.get('previewing') and d.get('activeSnapshot', '').startswith('snap-')" "initial state"
BASE_SNAP="$(python3 -c "import json,sys; print(json.loads(sys.argv[1])['activeSnapshot'])" "$INIT_STATE")"

# Write a draft widget + prefs and preview via CLI.
mkdir -p "$S1/data/knit/draft/widgets"
cat >"$S1/data/knit/draft/widgets/SmokeBadge.qml" <<'EOF'
import QtQuick
Text { text: "smoke" }
EOF
cat >"$S1/data/knit/draft/prefs.json" <<'EOF'
{"schemaVersion": 1, "userWidgets": ["SmokeBadge"]}
EOF

env -u HYPRLAND_INSTANCE_SIGNATURE -u QUICKSHELL_CONFIG \
  PATH="$S1/bin:$PATH" \
  XDG_CONFIG_HOME="$S1/config" \
  XDG_DATA_HOME="$S1/data" \
  XDG_STATE_HOME="$S1/state" \
  XDG_RUNTIME_DIR="$S1/run" \
  "$KNIT" user preview >/dev/null

ACTIVE_TARGET="$(readlink -f "$S1/data/knit/active")"
[[ "$ACTIVE_TARGET" == "$(readlink -f "$S1/data/knit/draft")" ]] || fail "expected active -> draft, got $ACTIVE_TARGET"

PREVIEW_STATE="$(sock_cmd "$SOCK" '{"type":"status"}' state)"
assert_json "$PREVIEW_STATE" "d.get('previewing') is True" "daemon sees previewing=true"
assert_json "$(cat "$S1/state/knit/overlay.json")" "d.get('previewing') is True" "overlay.json previewing=true"

# Undo via daemon socket (same path PromptBar / PreviewPill uses).
UNDO_STATE="$(sock_cmd "$SOCK" '{"type":"overlay","action":"undo"}' state)"
assert_json "$UNDO_STATE" "not d.get('previewing') and d.get('activeSnapshot') == '$BASE_SNAP'" "undo restores baseline snapshot"
[[ ! -e "$S1/data/knit/draft/widgets/SmokeBadge.qml" ]] || fail "undo should revert draft widget"

# Preview again and Keep via daemon socket.
mkdir -p "$S1/data/knit/draft/widgets"
cat >"$S1/data/knit/draft/widgets/SmokeBadge.qml" <<'EOF'
import QtQuick
Text { text: "smoke-kept" }
EOF
env -u HYPRLAND_INSTANCE_SIGNATURE -u QUICKSHELL_CONFIG \
  PATH="$S1/bin:$PATH" \
  XDG_CONFIG_HOME="$S1/config" \
  XDG_DATA_HOME="$S1/data" \
  XDG_STATE_HOME="$S1/state" \
  XDG_RUNTIME_DIR="$S1/run" \
  "$KNIT" user preview >/dev/null

KEEP_STATE="$(sock_cmd "$SOCK" '{"type":"overlay","action":"keep","message":"smoke keep"}' state)"
assert_json "$KEEP_STATE" "not d.get('previewing') and d.get('activeSnapshot', '').startswith('snap-') and d.get('activeSnapshot') != '$BASE_SNAP'" "keep promotes new snapshot"
KEPT_SNAP="$(python3 -c "import json,sys; print(json.loads(sys.argv[1])['activeSnapshot'])" "$KEEP_STATE")"
[[ -f "$S1/data/knit/snapshots/$KEPT_SNAP/widgets/SmokeBadge.qml" ]] || fail "$KEPT_SNAP missing SmokeBadge.qml"

kill -TERM "$SUP_PID"
wait "$SUP_PID" || true
SUP_PID=""
log "Suite 1 PASSED"

# =============================================================================
# Suite 2: Crash-Loop Watchdog Auto-Recovery (Real `knit run` Supervisor)
# =============================================================================
log "=== Suite 2: Crash-loop watchdog auto-recovery ==="
S2="$TMP_ROOT/suite2"
mkdir -p "$S2/config" "$S2/data" "$S2/state" "$S2/run" "$S2/bin"
chmod 700 "$S2/run"

# Fake `qs` crashes whenever active/CRASH_TRIGGER exists; once watchdog reverts
# active -> snapshots/$GOOD_SNAP, it marks HEALTHY and stays alive.
cat >"$S2/bin/qs" <<'EOF'
#!/usr/bin/env bash
for a in "$@"; do
  [[ "$a" == "ipc" ]] && exit 0
done
if [[ -f "$XDG_DATA_HOME/knit/active/CRASH_TRIGGER" ]]; then
  echo "QQmlApplicationEngine failed to load component: broken draft" >&2
  exit 1
fi
touch "$XDG_STATE_HOME/qs-healthy"
trap 'exit 0' TERM INT
while true; do sleep 0.2; done
EOF
chmod +x "$S2/bin/qs"

# Seed initial snapshot and good baseline, then create a crashing draft preview.
env -u HYPRLAND_INSTANCE_SIGNATURE -u QUICKSHELL_CONFIG \
  PATH="$S2/bin:$PATH" \
  XDG_CONFIG_HOME="$S2/config" \
  XDG_DATA_HOME="$S2/data" \
  XDG_STATE_HOME="$S2/state" \
  XDG_RUNTIME_DIR="$S2/run" \
  "$KNIT" user init >/dev/null

printf 'good\n' >"$S2/data/knit/draft/good.txt"
GOOD_SNAP="$(env -u HYPRLAND_INSTANCE_SIGNATURE -u QUICKSHELL_CONFIG \
  PATH="$S2/bin:$PATH" \
  XDG_CONFIG_HOME="$S2/config" \
  XDG_DATA_HOME="$S2/data" \
  XDG_STATE_HOME="$S2/state" \
  XDG_RUNTIME_DIR="$S2/run" \
  "$KNIT" user keep "good baseline")"

touch "$S2/data/knit/draft/CRASH_TRIGGER"
env -u HYPRLAND_INSTANCE_SIGNATURE -u QUICKSHELL_CONFIG \
  PATH="$S2/bin:$PATH" \
  XDG_CONFIG_HOME="$S2/config" \
  XDG_DATA_HOME="$S2/data" \
  XDG_STATE_HOME="$S2/state" \
  XDG_RUNTIME_DIR="$S2/run" \
  "$KNIT" user preview >/dev/null

env -u HYPRLAND_INSTANCE_SIGNATURE -u QUICKSHELL_CONFIG \
  PATH="$S2/bin:$PATH" \
  XDG_CONFIG_HOME="$S2/config" \
  XDG_DATA_HOME="$S2/data" \
  XDG_STATE_HOME="$S2/state" \
  XDG_RUNTIME_DIR="$S2/run" \
  "$KNIT" run >"$S2/supervisor.log" 2>&1 &
SUP_PID=$!

SOCK2="$S2/run/knit/knit.sock"
wait_for_socket "$SOCK2"

# Subscribe to knit.sock to capture watchdog events while recovery runs.
python3 - "$SOCK2" "$S2/watchdog-events.jsonl" <<'PY' &
import json, socket, sys, time

sock_path, out_path = sys.argv[1], sys.argv[2]
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.settimeout(12.0)
s.connect(sock_path)
f = s.makefile("rwb", buffering=0)
deadline = time.time() + 12.0
found_recovered = False
with open(out_path, "w", encoding="utf-8") as out:
    while time.time() < deadline:
        line = f.readline()
        if not line:
            break
        out.write(line.decode("utf-8"))
        out.flush()
        ev = json.loads(line.decode("utf-8"))
        if ev.get("type") == "watchdog" and ev.get("kind") == "recovered":
            found_recovered = True
            break
sys.exit(0 if found_recovered else 1)
PY
WATCH_PID=$!

# Wait for recovered qs to become healthy (3 crashes with 0.5s + 1.0s backoff ≈ 2s).
HEALTHY=0
for _ in $(seq 1 100); do
  if [[ -f "$S2/state/qs-healthy" ]]; then
    HEALTHY=1
    break
  fi
  sleep 0.1
done
[[ "$HEALTHY" -eq 1 ]] || {
  cat "$S2/supervisor.log" >&2
  fail "watchdog did not recover qs into healthy state"
}

if ! wait "$WATCH_PID"; then
  WATCH_PID=""
  cat "$S2/supervisor.log" >&2
  fail "watchdog event subscriber failed or timed out"
fi
WATCH_PID=""
python3 - "$S2/watchdog-events.jsonl" <<'PY' || fail "missing expected watchdog events"
import json, sys
with open(sys.argv[1], encoding="utf-8") as fh:
    events = [json.loads(line) for line in fh if line.strip()]
kinds = {e.get("kind") for e in events if e.get("type") == "watchdog"}
if not {"crash_loop", "recovered"}.issubset(kinds):
    sys.stderr.write(f"[smoke] missing watchdog kinds, got: {kinds}\n")
    sys.exit(1)
PY

ACTIVE2="$(readlink -f "$S2/data/knit/active")"
[[ "$ACTIVE2" == "$(readlink -f "$S2/data/knit/snapshots/$GOOD_SNAP")" ]] || fail "expected active -> snapshots/$GOOD_SNAP, got $ACTIVE2"
[[ -f "$S2/data/knit/draft/CRASH_TRIGGER" ]] || fail "expected draft/CRASH_TRIGGER to be preserved for debugging"

REC_STATE="$(sock_cmd "$SOCK2" '{"type":"status"}' state)"
assert_json "$REC_STATE" "not d.get('previewing') and d.get('activeSnapshot') == '$GOOD_SNAP' and 'broken draft' in d.get('lastRecovery', '')" "recovered state includes stderr reason"
assert_json "$(cat "$S2/state/knit/overlay.json")" "not d.get('previewing') and 'broken draft' in d.get('lastRecovery', '')" "overlay.json persisted lastRecovery"

kill -TERM "$SUP_PID"
wait "$SUP_PID" || true
SUP_PID=""
log "Suite 2 PASSED"

# =============================================================================
# Suite 3 (optional --live): Real Quickshell + Hyprland smoke test
# =============================================================================
if [[ "$LIVE_MODE" -eq 1 ]]; then
  log "=== Suite 3 (--live): Real Quickshell + isolated overlay ==="
  [[ -n "${WAYLAND_DISPLAY:-}" ]] || fail "--live requires an active Wayland session"

  if systemctl --user is-active --quiet quickshell.service 2>/dev/null; then
    SERVICE_WAS_ACTIVE=1
    log "Stopping quickshell.service temporarily (will restore on exit)..."
    systemctl --user stop quickshell.service
  fi

  S3="$TMP_ROOT/s3"
  S3_RUN="$S3/r"
  mkdir -p "$S3/config" "$S3/data" "$S3/state" "$S3_RUN"
  chmod 700 "$S3_RUN"

  # Bridge the host Wayland display socket (and Hyprland/PipeWire sockets if present)
  # into the short isolated runtime directory (<108-byte sun_path limit).
  if [[ "$WAYLAND_DISPLAY" != /* && -n "${XDG_RUNTIME_DIR:-}" && -e "$XDG_RUNTIME_DIR/$WAYLAND_DISPLAY" ]]; then
    ln -s "$XDG_RUNTIME_DIR/$WAYLAND_DISPLAY" "$S3_RUN/$WAYLAND_DISPLAY"
  fi
  if [[ -n "${XDG_RUNTIME_DIR:-}" && -d "$XDG_RUNTIME_DIR/hypr" ]]; then
    ln -s "$XDG_RUNTIME_DIR/hypr" "$S3_RUN/hypr"
  fi
  if [[ -n "${XDG_RUNTIME_DIR:-}" && -S "$XDG_RUNTIME_DIR/pipewire-0" ]]; then
    ln -s "$XDG_RUNTIME_DIR/pipewire-0" "$S3_RUN/pipewire-0"
  fi

  env -u QUICKSHELL_CONFIG \
    XDG_CONFIG_HOME="$S3/config" \
    XDG_DATA_HOME="$S3/data" \
    XDG_STATE_HOME="$S3/state" \
    XDG_RUNTIME_DIR="$S3_RUN" \
    "$KNIT" run "$REPO_ROOT/shell" >"$S3/live.log" 2>&1 &
  SUP_PID=$!

  SOCK3="$S3_RUN/knit/knit.sock"
  wait_for_socket "$SOCK3"

  wait_for_ipc_state() {
    local expr="$1"
    local desc="$2"
    local out=""
    local i
    for i in $(seq 1 80); do
      if out="$(env -u QUICKSHELL_CONFIG XDG_CONFIG_HOME="$S3/config" XDG_DATA_HOME="$S3/data" XDG_STATE_HOME="$S3/state" XDG_RUNTIME_DIR="$S3_RUN" "$KNIT" inspect ipc state 2>/dev/null)" && [[ -n "$out" ]]; then
        if python3 - "$out" "$expr" <<'PY' 2>/dev/null; then
import json, sys
data = json.loads(sys.argv[1])
sys.exit(0 if eval(sys.argv[2], {"__builtins__": {}}, {"d": data}) else 1)
PY
          return 0
        fi
      fi
      sleep 0.1
    done
    cat "$S3/live.log" >&2
    fail "timed out waiting for live qs IPC state ($desc); last response: ${out:-<none>}"
  }

  # Poll until real qs IPC responds and connects to knit.sock.
  wait_for_ipc_state "not d.get('previewing') and d.get('agentConnected') is True" "initial live state"

  # Preview a valid user widget AND a deliberately broken user widget to confirm
  # error-isolated UserWidgetSlot keeps the shell alive.
  mkdir -p "$S3/data/knit/draft/widgets"
  cat >"$S3/data/knit/draft/widgets/SmokeBadge.qml" <<'EOF'
import QtQuick
Text { text: "SMOKE"; color: "#DFC19E"; font.pixelSize: 11 }
EOF
  cat >"$S3/data/knit/draft/widgets/BrokenWidget.qml" <<'EOF'
import QtQuick
THIS IS INVALID QML {{{
EOF
  cat >"$S3/data/knit/draft/prefs.json" <<'EOF'
{"schemaVersion": 1, "userWidgets": ["SmokeBadge", "BrokenWidget"]}
EOF

  env -u QUICKSHELL_CONFIG XDG_CONFIG_HOME="$S3/config" XDG_DATA_HOME="$S3/data" XDG_STATE_HOME="$S3/state" XDG_RUNTIME_DIR="$S3_RUN" "$KNIT" user preview >/dev/null
  wait_for_ipc_state "d.get('previewing') is True and d.get('userWidgets') == ['SmokeBadge', 'BrokenWidget'] and d.get('agentConnected') is True" "live preview with broken widget"

  env -u QUICKSHELL_CONFIG XDG_CONFIG_HOME="$S3/config" XDG_DATA_HOME="$S3/data" XDG_STATE_HOME="$S3/state" XDG_RUNTIME_DIR="$S3_RUN" "$KNIT" user undo >/dev/null
  wait_for_ipc_state "not d.get('previewing') and d.get('userWidgets') == [] and d.get('agentConnected') is True" "live undo restored state"

  kill -TERM "$SUP_PID"
  wait "$SUP_PID" || true
  SUP_PID=""
  log "Suite 3 (--live) PASSED"
fi

log "ALL SMOKE TESTS PASSED"
