#!/bin/sh
# agy-sub steer hook (agy PreInvocation). Delivers agy_steer messages that
# Manager.Steer (internal/manager/steer.go) queued in $AGYBOT_JOB_DIR/inbox, by
# printing {"injectSteps":[{"userMessage":"..."}, ...]} before the agent's next
# model call. MEASURED on agy 1.5.30: a PreInvocation hook printing that object
# injects the message and the agent obeys it.
#
# Contract (SPEC.md, "semantics: steer"):
#   - outside a job (AGYBOT_JOB_DIR unset) or with no inbox: print {}.
#   - a message whose target is "" goes to the job's root conversation, that is
#     a payload whose conversationId equals its rootConversationId, or one with
#     no rootConversationId at all. A non-empty target goes only to the
#     conversation with that conversationId (for example one swarm worker).
#     MEASURED against agy 1.5.30 (TestSteerHookRealAgySmoke): a plain -p run's
#     PreInvocation payload carries both ids, equal, for the root conversation.
#   - a message is claimed by renaming it into inbox/claimed/. rename(2) is
#     atomic, so when several hooks race for one file (swarm workers share
#     AGYBOT_JOB_DIR) exactly one rename succeeds and only that hook delivers it.
#   - each delivery appends a steer_delivered line to $AGYBOT_JOB_DIR/events.ndjson.
#
# This script must never fail agy: every path exits 0 and prints exactly one
# JSON object. There is no `set -e` on purpose; each step that can fail falls
# back to {} or skips the one message. agy gives the hook a 10 s budget, so the
# work is a handful of jq calls and renames.

# Owner-only for everything this hook creates (inbox/claimed, events.ndjson):
# the job directory holds prompt text and is 0700 throughout (AGENTS.md).
umask 077

empty() {
	printf '{}\n'
	exit 0
}

# Read the payload first, whatever happens next, so agy never blocks writing it.
payload=$(cat 2>/dev/null) || payload=''

[ -n "${AGYBOT_JOB_DIR:-}" ] || empty
inbox=$AGYBOT_JOB_DIR/inbox
[ -d "$inbox" ] || empty
command -v jq >/dev/null 2>&1 || empty

# An unparseable payload says nothing about which conversation is asking, and
# guessing "root" could hand the leader's message to a worker. Deliver nothing.
printf '%s' "$payload" | jq -e 'type == "object"' >/dev/null 2>&1 || empty
conv=$(printf '%s' "$payload" | jq -r '.conversationId // "" | tostring' 2>/dev/null) || empty
root=$(printf '%s' "$payload" | jq -r '.rootConversationId // "" | tostring' 2>/dev/null) || empty

is_root=0
if [ -z "$root" ] || [ "$conv" = "$root" ]; then
	is_root=1
fi

claimed=$inbox/claimed
# Positional parameters collect the claimed files in glob (name, so send) order.
# The for list below is expanded once before the loop, so `set --` inside it is
# safe.
set --
for f in "$inbox"/*.json; do
	[ -f "$f" ] || continue
	# A file without a string message is skipped and left pending rather than
	# claimed, so a claim always ends in a delivery.
	target=$(jq -r 'if (.message | type) == "string" then (.target // "" | tostring) else error("no message") end' "$f" 2>/dev/null) || continue
	if [ -z "$target" ]; then
		[ "$is_root" = 1 ] || continue
	else
		[ "$target" = "$conv" ] || continue
	fi
	mkdir -p "$claimed" 2>/dev/null || continue
	dest=$claimed/${f##*/}
	# The claim. A hook that loses the race gets ENOENT here and moves on.
	mv -- "$f" "$dest" 2>/dev/null || continue
	set -- "$@" "$dest"
done

[ "$#" -gt 0 ] || empty

out=$(jq -cn '[inputs | {userMessage: .message}] | if length > 0 then {injectSteps: .} else {} end' "$@" 2>/dev/null) || out=''
if [ -z "$out" ]; then
	# Nothing will be injected, so hand the claims back: a message stays pending
	# for the next model call rather than being counted delivered and lost.
	for d in "$@"; do
		mv -- "$d" "$inbox/${d##*/}" 2>/dev/null || :
	done
	empty
fi

# Best effort: a failed event append must not cost the delivery.
jq -c --arg conv "$conv" \
	'{ts: (now | todate), kind: "steer_delivered", id: (.id // "" | tostring), conversation_id: $conv}' \
	"$@" >>"$AGYBOT_JOB_DIR/events.ndjson" 2>/dev/null || :

printf '%s\n' "$out"
exit 0
