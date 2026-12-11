#!/bin/sh
# Start/stop the lann web console detached from the current terminal.
# Usage:
#   scripts/web.sh start [addr]   # default addr: 0.0.0.0:8787
#   scripts/web.sh stop
#   scripts/web.sh status
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
BIN="${BIN:-$ROOT/lann}"
ADDR="${ADDR:-0.0.0.0:8787}"
PIDFILE="${PIDFILE:-/tmp/lann-web.pid}"
LOG="${LOG:-/tmp/lann-web.log}"

start() {
	if [ -f "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
		echo "lann web already running (pid $(cat "$PIDFILE"))"
		return 0
	fi
	if [ ! -x "$BIN" ]; then
		echo "binary not found: $BIN (run make build first)" >&2
		exit 1
	fi
	if [ $# -gt 0 ] && [ -n "${1:-}" ]; then
		ADDR="$1"
	fi
	setsid nohup "$BIN" web --addr "$ADDR" --log-level info >>"$LOG" 2>&1 </dev/null &
	echo $! >"$PIDFILE"
	echo "lann web started (pid $(cat "$PIDFILE")) on http://$ADDR"
	echo "log: $LOG"
}

stop() {
	if [ -f "$PIDFILE" ]; then
		pid=$(cat "$PIDFILE")
		kill "$pid" 2>/dev/null || true
		rm -f "$PIDFILE"
		echo "stopped pid $pid"
		return 0
	fi
	pkill -f 'lann web' 2>/dev/null || true
	echo "stopped"
}

status() {
	if [ -f "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
		echo "running (pid $(cat "$PIDFILE"))"
	else
		echo "not running"
		exit 1
	fi
}

case "${1:-start}" in
start) shift || true; start "${1:-}" ;;
stop) stop ;;
status) status ;;
*) echo "usage: $0 start|stop|status [addr]" >&2; exit 2 ;;
esac
