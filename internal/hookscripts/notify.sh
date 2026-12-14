#!/bin/sh
# Antigravity Stop hook for agy-sub (SPEC.md).
# Must never block agy: always prints {} on stdout and exits 0.
# Only posts when AGY_BOT_HOOK_ENV names a mode 600 env file, or when
# AGY_BOT_HOOK_FROM_ENV=1 and WEBHOOK_URL is already in the environment.
# A file that is not mode 600 is refused on stderr. The hook still prints {}
# and exits 0 so agy is not blocked.

finish() {
	printf '{}\n'
	exit 0
}

# Drain stdin before any early exit so agy never hits SIGPIPE writing the hook payload.
payload=$(cat 2>/dev/null || true)

hook_source=
if [ -n "${AGY_BOT_HOOK_ENV:-}" ]; then
	if [ ! -f "$AGY_BOT_HOOK_ENV" ] || [ ! -r "$AGY_BOT_HOOK_ENV" ]; then
		finish
	fi
	mode=
	if mode=$(stat -c '%a' "$AGY_BOT_HOOK_ENV" 2>/dev/null); then
		:
	elif mode=$(stat -f '%OLp' "$AGY_BOT_HOOK_ENV" 2>/dev/null); then
		:
	fi
	# Drop one leading zero so 0600 and 600 compare the same.
	case "${mode#0}" in
	600) hook_source=file ;;
	*)
		printf 'agy-sub: %s must be mode 600 (chmod 600); it is %s\n' "$AGY_BOT_HOOK_ENV" "${mode:-unknown}" >&2
		finish
		;;
	esac
elif [ "${AGY_BOT_HOOK_FROM_ENV:-}" = "1" ] && [ -n "${WEBHOOK_URL:-}" ]; then
	hook_source=env
else
	finish
fi

if ! command -v jq >/dev/null 2>&1 || ! command -v openssl >/dev/null 2>&1 || ! command -v curl >/dev/null 2>&1; then
	finish
fi

if [ -z "$payload" ] || ! printf '%s' "$payload" | jq -e 'type == "object"' >/dev/null 2>&1; then
	finish
fi

# Keep any files created inside the job dir owner-only (0600).
umask 077

# Parse KEY=value lines via jq instead of shell sourcing so unquoted query
# strings (&), escaped quotes in double-quoted secrets, or special characters
# match Go's notify.LoadEnv exactly and are never executed as shell syntax.
if [ "$hook_source" = "file" ]; then
env_json=$(jq -Rs '
	def ltrim: sub("^[ \t]+"; "");
	def rtrim: sub("[ \t]+$"; "");
	def unescape_dq:
		explode as $cs
		| {i: 0, n: ($cs | length), out: [], done: false}
		| until(.done or .i >= .n;
			($cs[.i]) as $c
			| if $c == 34 then
				.done = true
			  elif $c == 92 and (.i + 1) < .n then
				($cs[.i + 1]) as $nxt
				| .out += (
					if $nxt == 34 or $nxt == 92 or $nxt == 36 then [$nxt]
					elif $nxt == 110 then [10]
					elif $nxt == 114 then [13]
					elif $nxt == 116 then [9]
					else [92, $nxt]
					end
				)
				| .i += 2
			  else
				.out += [$c]
				| .i += 1
			  end
		)
		| .out | implode;
	def parse_val($raw):
		($raw | ltrim) as $s
		| (($s | length) < ($raw | length)) as $had_space
		| if $s == "" then ""
		  elif ($s | startswith("\u0027")) then
			($s[1:]) as $rest
			| ($rest | index("\u0027")) as $end
			| if $end != null then $rest[0:$end] else ($rest | rtrim) end
		  elif ($s | startswith("\"")) then
			($s[1:] | unescape_dq)
		  elif ($s | startswith("#")) and $had_space then
			""
		  else
			$s | sub("[ \t]#.*$"; "") | rtrim
		  end;
	reduce (split("\n")[]) as $rawLine (
		{WEBHOOK_URL: "", WEBHOOK_SECRET: "", BOT: ""};
		($rawLine | sub("\r$"; "") | ltrim | rtrim) as $line0
		| if $line0 == "" or ($line0 | startswith("#")) then .
		  else
			(if ($line0 | test("^export[ \t]")) then ($line0 | sub("^export[ \t]+"; "") | ltrim) else $line0 end) as $line
			| ($line | index("=")) as $eq
			| if $eq == null then .
			  else
				($line[0:$eq] | rtrim) as $key
				| parse_val($line[$eq+1:]) as $val
				| if $key == "WEBHOOK_URL" or $key == "WEBHOOK_SECRET" or $key == "BOT" then .[$key] = $val else . end
			  end
		  end
	)
' "$AGY_BOT_HOOK_ENV" 2>/dev/null || true)

WEBHOOK_URL=$(printf '%s' "$env_json" | jq -r '.WEBHOOK_URL // ""' 2>/dev/null || true)
WEBHOOK_SECRET=$(printf '%s' "$env_json" | jq -r '.WEBHOOK_SECRET // ""' 2>/dev/null || true)
BOT=$(printf '%s' "$env_json" | jq -r '.BOT // ""' 2>/dev/null || true)
fi

cr=$(printf '\r')
post_bg() {
	body=$1
	[ -n "$WEBHOOK_URL" ] || return 0
	sig=$(printf '%s' "$body" | openssl dgst -sha256 -hmac "$WEBHOOK_SECRET" 2>/dev/null || true)
	sig=${sig%"$cr"}
	sig=${sig##* }
	[ -n "$sig" ] || return 0
	# Close all inherited stdio fds on the background subshell so callers
	# reading stdout/stderr return immediately instead of waiting on curl.
	(
		printf '%s' "$body" | curl -sS --max-time 10 \
			-H 'Content-Type: application/json' \
			-H "X-Hub-Signature-256: sha256=$sig" \
			--data-binary @- \
			-- "$WEBHOOK_URL" >/dev/null 2>&1 || true
	) </dev/null >/dev/null 2>&1 &
}

conv_id=$(printf '%s' "$payload" | jq -r 'first((.conversationId, .conversation_id) | select(type == "string" and length > 0)) // ""' 2>/dev/null || true)
root_id=$(printf '%s' "$payload" | jq -r 'first((.rootConversationId, .root_conversation_id, .conversationId, .conversation_id) | select(type == "string" and length > 0)) // ""' 2>/dev/null || true)
reason=$(printf '%s' "$payload" | jq -r 'first((.terminationReason, .termination_reason, .reason) | select(type == "string" and length > 0)) // ""' 2>/dev/null || true)
fully_idle_json=$(printf '%s' "$payload" | jq -r '
	if has("fullyIdle") then
		if .fullyIdle == null then "null" elif .fullyIdle == false then "false" else "true" end
	elif has("fully_idle") then
		if .fully_idle == null then "null" elif .fully_idle == false then "false" else "true" end
	else
		"null"
	end
' 2>/dev/null || true)
[ -n "$fully_idle_json" ] || fully_idle_json="null"

if [ -n "${AGYBOT_JOB_DIR:-}" ]; then
	kind=""
	if [ "$conv_id" != "$root_id" ] || [ "$reason" = "TERMINAL_CUSTOM_HOOK" ]; then
		kind="worker_stop"
	elif [ "$fully_idle_json" = "false" ]; then
		kind="leader_paused"
	else
		# Root stop with fullyIdle != false: the supervisor owns the done webhook.
		finish
	fi

	ts=$(date -u '+%Y-%m-%dT%H:%M:%SZ' 2>/dev/null || true)
	ev_line=$(jq -cn \
		--arg ts "$ts" \
		--arg kind "$kind" \
		--arg conv "$conv_id" \
		--arg root "$root_id" \
		--arg reason "$reason" \
		--argjson fully_idle "$fully_idle_json" \
		'{ts:$ts, kind:$kind, conversation_id:$conv, root:$root, reason:$reason, fully_idle:$fully_idle}' 2>/dev/null || true)
	if [ -n "$ev_line" ] && [ -d "$AGYBOT_JOB_DIR" ]; then
		printf '%s\n' "$ev_line" >> "$AGYBOT_JOB_DIR/events.ndjson" 2>/dev/null || true
	fi

	if [ -n "$WEBHOOK_URL" ] && [ -d "$AGYBOT_JOB_DIR" ]; then
		last_file="$AGYBOT_JOB_DIR/.last_progress"
		now=$(date +%s 2>/dev/null || printf '0')
		last=0
		if [ -r "$last_file" ]; then
			raw_last=$(cat "$last_file" 2>/dev/null || true)
			case "$raw_last" in
				''|*[!0-9]*) last=0 ;;
				*) last=$raw_last ;;
			esac
		fi
		if [ "$last" -eq 0 ] || [ $((now - last)) -ge 60 ]; then
			# Write via temp file + rename so concurrent hooks never observe a
			# truncated empty .last_progress file.
			tmp_last="$last_file.tmp.$$"
			if printf '%s\n' "$now" > "$tmp_last" 2>/dev/null; then
				mv -f "$tmp_last" "$last_file" 2>/dev/null || rm -f "$tmp_last" 2>/dev/null || true
			fi
			job_id=""
			if [ -r "$AGYBOT_JOB_DIR/meta.json" ]; then
				job_id=$(jq -r '.id // empty' "$AGYBOT_JOB_DIR/meta.json" 2>/dev/null || true)
			fi
			if [ -z "$job_id" ]; then
				job_id=$(basename "$AGYBOT_JOB_DIR" 2>/dev/null || true)
			fi
			case "$kind" in
				worker_stop)
					if [ -n "$reason" ]; then
						summary="worker stopped ($reason)"
					else
						summary="worker stopped"
					fi
					;;
				*)
					if [ -n "$reason" ]; then
						summary="leader paused ($reason)"
					else
						summary="leader paused"
					fi
					;;
			esac
			prog_body=$(jq -cn \
				--arg bot "$BOT" \
				--arg job_id "$job_id" \
				--arg conv "$conv_id" \
				--arg kind "$kind" \
				--arg summary "$summary" \
				'{source:"agy-sub", event:"progress", bot:$bot, job_id:$job_id, conversation_id:$conv, kind:$kind, summary:$summary}' 2>/dev/null || true)
			[ -n "$prog_body" ] && post_bg "$prog_body"
		fi
	fi
	finish
fi

# Legacy mode (AGYBOT_JOB_DIR unset): post done only when the root conversation stops idle.
if [ "$conv_id" != "$root_id" ] || [ "$fully_idle_json" = "false" ]; then
	finish
fi

cwd=$(printf '%s' "$payload" | jq -r 'first((.cwd, .workingDirectory) | select(type == "string" and length > 0)) // ""' 2>/dev/null || true)
model=$(printf '%s' "$payload" | jq -r 'first((.model, .modelId) | select(type == "string" and length > 0)) // ""' 2>/dev/null || true)
prompt=$(printf '%s' "$payload" | jq -r '(first((.prompt, .userPrompt) | select(type == "string" and length > 0)) // "") | .[0:300]' 2>/dev/null || true)
transcript_path=$(printf '%s' "$payload" | jq -r 'first((.transcriptPath, .transcript_path, .transcript) | select(type == "string" and length > 0)) // ""' 2>/dev/null || true)

final=""
if [ -n "$transcript_path" ] && [ -f "$transcript_path" ] && [ -r "$transcript_path" ]; then
	final=$(jq -rs '
		def non_empty: select(type == "string" and length > 0);
		(if length == 1 and (.[0] | type) == "object" and (.[0].steps | type) == "array" then .[0].steps
		 elif length == 1 and (.[0] | type) == "array" then .[0]
		 else . end)
		| map(select((.type // .stepType // .step_type // "") | tostring | test("PLANNER_RESPONSE")))
		| map(first(
			.plannerResponse.modifiedResponse?,
			.plannerResponse.response?,
			.planner_response.modified_response?,
			.planner_response.response?,
			.response?,
			.text?,
			.content?
			| non_empty) // empty)
		| last // ""
		| .[0:3000]
	' "$transcript_path" 2>/dev/null || true)
	if [ -z "$prompt" ]; then
		prompt=$(jq -rs '
			def non_empty: select(type == "string" and length > 0);
			(if length == 1 and (.[0] | type) == "object" and (.[0].steps | type) == "array" then .[0].steps
			 elif length == 1 and (.[0] | type) == "array" then .[0]
			 else . end)
			| map(select((.type // .stepType // .step_type // "") | tostring | test("USER_INPUT")))
			| map(first(
				.userInput.userResponse?,
				.userInput.items[0]?.text?,
				.user_input.user_response?,
				.prompt?,
				.text?,
				.content?
				| non_empty) // empty)
			| first // ""
			| .[0:300]
		' "$transcript_path" 2>/dev/null || true)
	fi
fi
if [ -z "$final" ]; then
	final=$(printf '%s' "$payload" | jq -r '(first((.final, .response) | select(type == "string" and length > 0)) // "") | .[0:3000]' 2>/dev/null || true)
fi

legacy_body=$(jq -cn \
	--arg bot "$BOT" \
	--arg conv "$conv_id" \
	--arg cwd "$cwd" \
	--arg model "$model" \
	--arg reason "$reason" \
	--arg prompt "$prompt" \
	--arg final "$final" \
	'{source:"agy-stop-hook", event:"done", bot:$bot, conversation_id:$conv, cwd:$cwd, model:$model, reason:$reason, prompt:$prompt, final:$final}' 2>/dev/null || true)
[ -n "$legacy_body" ] && post_bg "$legacy_body"

finish
