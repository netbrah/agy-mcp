//go:build linux || darwin

package hookscripts

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

// These tests run the embedded steer.sh (the bytes the installer writes) under
// /bin/sh with jq, the way agy runs a PreInvocation hook: payload on stdin, the
// job's env inherited from the supervisor.

func requireJQ(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed; steer.sh needs it")
	}
}

// writeSteerScript writes the embedded script to a temp file.
func writeSteerScript(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "steer.sh")
	if err := os.WriteFile(p, Steer, 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// steerJob is a job dir with an inbox, laid out as Manager.Steer leaves it.
type steerJob struct {
	dir, inbox, claimed string
}

func newSteerJob(t *testing.T) steerJob {
	t.Helper()
	dir := testutil.StateDir(t)
	inbox := filepath.Join(dir, jobstore.InboxDir)
	if err := os.Mkdir(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	return steerJob{dir: dir, inbox: inbox, claimed: filepath.Join(inbox, manager.SteerClaimedDir)}
}

// queue writes one inbox file in Manager.Steer's format and returns its name.
func (j steerJob) queue(t *testing.T, seq int, id, msg, target string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"id": id, "message": msg, "target": target, "created_at": "2026-12-14T08:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%019d-%s.json", 1765699200000000000+seq, id)
	if err := os.WriteFile(filepath.Join(j.inbox, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func (j steerJob) pending(t *testing.T) []string  { t.Helper(); return listJSON(t, j.inbox) }
func (j steerJob) claimedL(t *testing.T) []string { t.Helper(); return listJSON(t, j.claimed) }

func listJSON(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".json") {
			out = append(out, e.Name())
		}
	}
	return out
}

func (j steerJob) events(t *testing.T) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(j.dir, jobstore.EventsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var ev map[string]any
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("events.ndjson line %q is not JSON: %v", sc.Text(), err)
		}
		out = append(out, ev)
	}
	return out
}

// hookOut is steer.sh's stdout. Steps is nil for {}.
type hookOut struct {
	InjectSteps []struct {
		UserMessage string `json:"userMessage"`
	} `json:"injectSteps"`
}

func (h hookOut) messages() []string {
	out := make([]string, 0, len(h.InjectSteps))
	for _, s := range h.InjectSteps {
		out = append(out, s.UserMessage)
	}
	return out
}

// runSteer runs the script once and enforces the never-fail-agy contract: exit
// 0 and exactly one JSON object on stdout.
func runSteer(t *testing.T, script, jobDir, payload string) hookOut {
	t.Helper()
	stdout, stderr, err := execSteer(script, jobDir, payload)
	if err != nil {
		t.Fatalf("steer.sh failed: %v (stderr %q)", err, stderr)
	}
	return decodeHookOut(t, stdout)
}

// execSteer runs the script without touching t, so it is safe off the test
// goroutine.
func execSteer(script, jobDir, payload string) (stdout []byte, stderr string, err error) {
	cmd := exec.Command("/bin/sh", script)
	cmd.Env = filteredEnv()
	if jobDir != "" {
		cmd.Env = append(cmd.Env, "AGYBOT_JOB_DIR="+jobDir)
	}
	cmd.Stdin = strings.NewReader(payload)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.Bytes(), errb.String(), err
}

func decodeHookOut(t *testing.T, raw []byte) hookOut {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil {
		t.Fatalf("stdout %q is not a JSON object: %v", raw, err)
	}
	if dec.More() {
		t.Fatalf("stdout %q holds more than one JSON value", raw)
	}
	var h hookOut
	if err := json.Unmarshal(raw, &h); err != nil {
		t.Fatalf("stdout %q: %v", raw, err)
	}
	if _, ok := obj["injectSteps"]; ok && len(h.InjectSteps) == 0 {
		t.Fatalf("stdout %q carries an empty injectSteps; want {} when nothing is delivered", raw)
	}
	return h
}

// filteredEnv drops the bot hook variables (TestMain already unsets them; this
// is a second guard), so a hook a test starts can neither steer a real job nor
// reach the owner's real webhook through AGY_BOT_HOOK_ENV.
func filteredEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "AGYBOT_JOB_DIR=") ||
			strings.HasPrefix(kv, "AGY_BOT_HOOK_ENV=") ||
			strings.HasPrefix(kv, "AGY_BOT=") ||
			strings.HasPrefix(kv, "AGY_BOT_HOOK_FROM_ENV=") ||
			strings.HasPrefix(kv, "WEBHOOK_URL=") ||
			strings.HasPrefix(kv, "WEBHOOK_SECRET=")
	})
}

const (
	rootPayload   = `{"hookEventName":"PreInvocation","conversationId":"root-1","rootConversationId":"root-1","invocationNum":3}`
	workerPayload = `{"hookEventName":"PreInvocation","conversationId":"worker-a","rootConversationId":"root-1"}`
	otherPayload  = `{"hookEventName":"PreInvocation","conversationId":"worker-b","rootConversationId":"root-1"}`
	// agy's documented PreInvocation payload names only conversationId; with no
	// rootConversationId the caller is taken to be the root.
	noRootPayload = `{"hookEventName":"PreInvocation","conversationId":"solo-1"}`
)

func TestSteerHookNoJobOrInbox(t *testing.T) {
	requireJQ(t)
	script := writeSteerScript(t)
	if h := runSteer(t, script, "", rootPayload); h.InjectSteps != nil {
		t.Fatalf("outside a job: %+v, want {}", h)
	}
	if h := runSteer(t, script, testutil.StateDir(t), rootPayload); h.InjectSteps != nil {
		t.Fatalf("no inbox: %+v, want {}", h)
	}
	j := newSteerJob(t)
	if h := runSteer(t, script, j.dir, rootPayload); h.InjectSteps != nil {
		t.Fatalf("empty inbox: %+v, want {}", h)
	}
}

func TestSteerHookRootDeliversUntargetedInOrder(t *testing.T) {
	requireJQ(t)
	script := writeSteerScript(t)
	j := newSteerJob(t)
	// Quotes, backslashes, newlines and non-ASCII must round-trip exactly.
	m1 := "first: \"quoted\" \\ back\nslash"
	m2 := "second ✓ · ünïcode $(not run) `nor this`"
	n1 := j.queue(t, 1, "id1", m1, "")
	nw := j.queue(t, 2, "idw", "for worker a", "worker-a")
	n2 := j.queue(t, 3, "id2", m2, "")

	h := runSteer(t, script, j.dir, rootPayload)
	if got := h.messages(); !slices.Equal(got, []string{m1, m2}) {
		t.Fatalf("injected %q, want %q", got, []string{m1, m2})
	}
	if got := j.pending(t); !slices.Equal(got, []string{nw}) {
		t.Fatalf("pending = %v, want only the worker's %v", got, nw)
	}
	if got := j.claimedL(t); !slices.Equal(got, []string{n1, n2}) {
		t.Fatalf("claimed = %v, want %v", got, []string{n1, n2})
	}
	evs := j.events(t)
	if len(evs) != 2 {
		t.Fatalf("events = %v, want 2 steer_delivered lines", evs)
	}
	for i, wantID := range []string{"id1", "id2"} {
		ev := evs[i]
		if ev["kind"] != "steer_delivered" || ev["id"] != wantID || ev["conversation_id"] != "root-1" {
			t.Fatalf("event %d = %v", i, ev)
		}
		if ts, _ := ev["ts"].(string); ts == "" {
			t.Fatalf("event %d has no ts: %v", i, ev)
		}
	}
	// Owner-only, like everything under the state root.
	for _, p := range []string{j.claimed, filepath.Join(j.dir, jobstore.EventsFile)} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s mode = %o, want no group/other bits", p, fi.Mode().Perm())
		}
	}

	// A second invocation finds nothing new for the root.
	if h := runSteer(t, script, j.dir, rootPayload); h.InjectSteps != nil {
		t.Fatalf("second root call: %+v, want {}", h)
	}
}

func TestSteerHookMissingRootIDCountsAsRoot(t *testing.T) {
	requireJQ(t)
	script := writeSteerScript(t)
	j := newSteerJob(t)
	j.queue(t, 1, "id1", "hello root", "")
	h := runSteer(t, script, j.dir, noRootPayload)
	if got := h.messages(); !slices.Equal(got, []string{"hello root"}) {
		t.Fatalf("injected %q", got)
	}
}

func TestSteerHookWorkerTargetMatch(t *testing.T) {
	requireJQ(t)
	script := writeSteerScript(t)
	j := newSteerJob(t)
	nr := j.queue(t, 1, "idr", "for the leader", "")
	j.queue(t, 2, "idw", "for worker a", "worker-a")

	h := runSteer(t, script, j.dir, workerPayload)
	if got := h.messages(); !slices.Equal(got, []string{"for worker a"}) {
		t.Fatalf("worker injected %q, want only its own message", got)
	}
	if got := j.pending(t); !slices.Equal(got, []string{nr}) {
		t.Fatalf("pending = %v, want the leader's message untouched", got)
	}
	evs := j.events(t)
	if len(evs) != 1 || evs[0]["id"] != "idw" || evs[0]["conversation_id"] != "worker-a" {
		t.Fatalf("events = %v", evs)
	}
}

func TestSteerHookNonMatchLeavesInbox(t *testing.T) {
	requireJQ(t)
	script := writeSteerScript(t)
	j := newSteerJob(t)
	j.queue(t, 1, "idr", "for the leader", "")
	j.queue(t, 2, "idw", "for worker a", "worker-a")
	before := j.pending(t)

	if h := runSteer(t, script, j.dir, otherPayload); h.InjectSteps != nil {
		t.Fatalf("non-matching worker got %+v, want {}", h)
	}
	if got := j.pending(t); !slices.Equal(got, before) {
		t.Fatalf("pending = %v, want %v untouched", got, before)
	}
	if evs := j.events(t); len(evs) != 0 {
		t.Fatalf("events = %v, want none", evs)
	}
}

// A payload the hook cannot parse names no conversation, so nothing is claimed:
// guessing "root" could hand the leader's message to a worker.
func TestSteerHookBadPayloadDeliversNothing(t *testing.T) {
	requireJQ(t)
	script := writeSteerScript(t)
	j := newSteerJob(t)
	j.queue(t, 1, "idr", "for the leader", "")
	for _, payload := range []string{"", "not json", "[]", `"str"`} {
		if h := runSteer(t, script, j.dir, payload); h.InjectSteps != nil {
			t.Fatalf("payload %q: got %+v, want {}", payload, h)
		}
	}
	if got := j.pending(t); len(got) != 1 {
		t.Fatalf("pending = %v, want the message untouched", got)
	}
}

// A corrupt inbox file is skipped and left pending, not claimed and lost, and
// does not stop the valid message after it.
func TestSteerHookSkipsCorruptFile(t *testing.T) {
	requireJQ(t)
	script := writeSteerScript(t)
	j := newSteerJob(t)
	bad := "1765699200000000000-bad.json"
	if err := os.WriteFile(filepath.Join(j.inbox, bad), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	noMsg := "1765699200000000001-nomsg.json"
	if err := os.WriteFile(filepath.Join(j.inbox, noMsg), []byte(`{"id":"x","target":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	j.queue(t, 5, "good", "valid one", "")

	h := runSteer(t, script, j.dir, rootPayload)
	if got := h.messages(); !slices.Equal(got, []string{"valid one"}) {
		t.Fatalf("injected %q", got)
	}
	if got := j.pending(t); !slices.Equal(got, []string{bad, noMsg}) {
		t.Fatalf("pending = %v, want the two unusable files left in place", got)
	}
}

// If the final jq that builds injectSteps fails after messages were claimed,
// nothing is injected, so the claims go back to the inbox: a message is never
// counted delivered (in claimed/) without having been printed to agy.
func TestSteerHookReturnsClaimsWhenOutputFails(t *testing.T) {
	requireJQ(t)
	realJQ, _ := exec.LookPath("jq")
	script := writeSteerScript(t)
	j := newSteerJob(t)
	name := j.queue(t, 1, "m1", "keep me", "")

	// A jq shim that fails only the -cn call steer.sh uses to build its output.
	bin := t.TempDir()
	shim := "#!/bin/sh\n[ \"$1\" = -cn ] && exit 5\nexec " + realJQ + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "jq"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", script)
	cmd.Env = append(slices.DeleteFunc(filteredEnv(), func(kv string) bool { return strings.HasPrefix(kv, "PATH=") }),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "AGYBOT_JOB_DIR="+j.dir)
	cmd.Stdin = strings.NewReader(rootPayload)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("steer.sh failed: %v", err)
	}
	if h := decodeHookOut(t, out); len(h.InjectSteps) != 0 {
		t.Fatalf("injected %q, want {}", h.messages())
	}
	if got := j.pending(t); !slices.Equal(got, []string{name}) {
		t.Fatalf("pending = %v, want %s handed back", got, name)
	}
	if got := j.claimedL(t); len(got) != 0 {
		t.Fatalf("claimed = %v, want none", got)
	}
}

// Swarm workers share AGYBOT_JOB_DIR, so several hooks can race for one
// message. The rename claim must hand it to exactly one of them.
func TestSteerHookConcurrentClaimDeliversOnce(t *testing.T) {
	requireJQ(t)
	script := writeSteerScript(t)
	const rounds, racers = 15, 8
	for round := range rounds {
		j := newSteerJob(t)
		j.queue(t, 1, "only", "exactly once", "")

		type result struct {
			stdout []byte
			stderr string
			err    error
		}
		results := make([]result, racers)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range racers {
			wg.Go(func() {
				<-start
				stdout, stderr, err := execSteer(script, j.dir, noRootPayload)
				results[i] = result{stdout, stderr, err}
			})
		}
		close(start)
		wg.Wait()

		delivered := 0
		for _, r := range results {
			if r.err != nil {
				t.Fatalf("round %d: steer.sh failed: %v (stderr %q)", round, r.err, r.stderr)
			}
			for _, m := range decodeHookOut(t, r.stdout).messages() {
				if m != "exactly once" {
					t.Fatalf("round %d: unexpected message %q", round, m)
				}
				delivered++
			}
		}
		if delivered != 1 {
			t.Fatalf("round %d: message delivered %d times across %d hooks, want exactly 1", round, delivered, racers)
		}
		if evs := j.events(t); len(evs) != 1 {
			t.Fatalf("round %d: %d steer_delivered events, want 1", round, len(evs))
		}
		if got := j.claimedL(t); len(got) != 1 {
			t.Fatalf("round %d: claimed = %v", round, got)
		}
	}
}

// steer.sh cannot import the Go constants, so it spells the job-dir names out.
// This pins the two together: renaming a constant fails here until the script
// is updated too.
func TestSteerHookUsesSharedLayout(t *testing.T) {
	if jobstore.InboxDir != "inbox" || jobstore.EventsFile != "events.ndjson" || manager.SteerClaimedDir != "claimed" {
		t.Fatal("steer.sh hardcodes inbox/, inbox/claimed/ and events.ndjson; update it with the constants")
	}
	for _, lit := range []string{"/inbox", "/claimed", "/events.ndjson"} {
		if !bytes.Contains(Steer, []byte(lit)) {
			t.Fatalf("steer.sh no longer mentions %q", lit)
		}
	}
}
