#!/bin/sh
if [ -z "${AGYBOT_JOB_DIR:-}" ]; then
	cat >/dev/null 2>&1 || true
	printf '{}\n'
	exit 0
fi
dir=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
exec node "$dir/agy-session-hook.mjs" --event pre-tool-use
