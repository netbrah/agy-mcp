//go:build linux || darwin

package manager

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
)

// liveSteerJob stages a job whose supervisor is a live process, so Status
// derives it as running.
func liveSteerJob(t *testing.T) (*Manager, string) {
	t.Helper()
	pid, exePath := startFakeLiveSupervisor(t)
	m := newManager(t, managerOpts{agyPath: "/usr/bin/agy", supervisorExe: exePath, defaultTimeout: time.Minute})
	meta := jobstore.Meta{ID: "steer-live", Cwd: t.TempDir(), PID: pid, BootID: readBootID(), StartedAt: time.Now()}
	if ticks, ok := readStartTimeTicks(pid); ok {
		meta.StartTimeTicks = ticks
	}
	dir, err := m.store.Create(meta)
	if err != nil {
		t.Fatalf("create live job: %v", err)
	}
	if st, err := m.State(meta.ID); err != nil || st != StateRunning {
		t.Fatalf("staged job state = %q, %v; want running", st, err)
	}
	return m, dir
}

var steerFileName = regexp.MustCompile(`^[0-9]{19}-[0-9a-f]{24}\.json$`)

func TestSteerQueuesMessageForRunningJob(t *testing.T) {
	m, dir := liveSteerJob(t)
	inbox := filepath.Join(dir, jobstore.InboxDir)

	const msg = "stop refactoring and \"just\" fix the test\nsecond line"
	ack, err := m.Steer("steer-live", msg, "")
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if ack.JobID != "steer-live" || ack.Target != "" || ack.MessageID == "" {
		t.Fatalf("ack = %+v", ack)
	}
	if filepath.Dir(ack.Path) != inbox || !steerFileName.MatchString(filepath.Base(ack.Path)) {
		t.Fatalf("ack.Path = %q, want inbox/<unixnano>-<hex>.json", ack.Path)
	}
	if filepath.Base(ack.Path) != ack.MessageID+".json" {
		t.Fatalf("file %q is not named after message id %q", filepath.Base(ack.Path), ack.MessageID)
	}

	fi, err := os.Stat(inbox)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		t.Fatalf("inbox mode = %o, want 700", perm)
	}
	fi, err = os.Stat(ack.Path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("message mode = %o, want 600", perm)
	}

	raw, err := os.ReadFile(ack.Path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("message file is not JSON: %v", err)
	}
	if got["id"] != ack.MessageID || got["message"] != msg {
		t.Fatalf("message file = %s", raw)
	}
	// target is written even when empty, so the hook never has to interpret an
	// absent key.
	if tgt, ok := got["target"]; !ok || tgt != "" {
		t.Fatalf("target = %v (present %v), want \"\"", tgt, ok)
	}
	if ts, _ := got["created_at"].(string); ts == "" {
		t.Fatalf("created_at missing: %s", raw)
	} else if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		t.Fatalf("created_at %q: %v", ts, err)
	}

	ack2, err := m.Steer("steer-live", "worker: check the parser", " worker-conv-1 ")
	if err != nil {
		t.Fatalf("second Steer: %v", err)
	}
	if ack2.Target != "worker-conv-1" {
		t.Fatalf("target = %q, want trimmed worker-conv-1", ack2.Target)
	}

	// Names sort in send order, which is the order the hook delivers in, and no
	// temp file is left behind for the hook's glob to trip on.
	entries, err := os.ReadDir(inbox)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{filepath.Base(ack.Path), filepath.Base(ack2.Path)}
	if !slices.Equal(names, want) {
		t.Fatalf("inbox = %v, want exactly %v in that order", names, want)
	}

	p, d, err := m.SteerState("steer-live")
	if err != nil || p != 2 || d != 0 {
		t.Fatalf("SteerState = %d, %d, %v; want 2, 0, nil", p, d, err)
	}
}

// A symlink where the inbox should be is refused instead of followed, so a
// planted link cannot redirect where steer messages are written.
func TestSteerRefusesSymlinkedInbox(t *testing.T) {
	m, dir := liveSteerJob(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(dir, jobstore.InboxDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Steer("steer-live", "hi", ""); err == nil {
		t.Fatal("Steer wrote through a symlinked inbox")
	}
	entries, _ := os.ReadDir(elsewhere)
	if len(entries) != 0 {
		t.Fatalf("symlink target got %d entries", len(entries))
	}
}

// The exit-code sentinel decides a job is over even while its supervisor
// process is still alive (it writes the sentinel last, then exits).
func TestSteerRefusesJobWithSentinelButLiveSupervisor(t *testing.T) {
	m, _ := liveSteerJob(t)
	if err := m.store.WriteExitCode("steer-live", 0); err != nil {
		t.Fatal(err)
	}
	_, err := m.Steer("steer-live", "hi", "")
	if !errors.Is(err, ErrSteerFinished) {
		t.Fatalf("Steer error = %v, want ErrSteerFinished", err)
	}
}

// A job that ends between Steer's state check and its write gets the message
// withdrawn: the caller sees ErrSteerFinished, never an ack for a message no
// hook will claim. The race is staged by ending the job from the post-write
// seam.
func TestSteerWithdrawsMessageWhenJobEndsDuringWrite(t *testing.T) {
	m, _ := liveSteerJob(t)
	steerAfterWrite = func(string) {
		if err := m.store.WriteExitCode("steer-live", 0); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { steerAfterWrite = nil })

	_, err := m.Steer("steer-live", "hi", "")
	if !errors.Is(err, ErrSteerFinished) {
		t.Fatalf("Steer error = %v, want ErrSteerFinished", err)
	}
	p, _, err := m.SteerState("steer-live")
	if err != nil || p != 0 {
		t.Fatalf("pending = %d, %v after withdrawal; want 0", p, err)
	}
}

// If the hook already claimed the message when the job ends, it was delivered,
// so the steer stands and is acknowledged.
func TestSteerKeepsAckWhenClaimedBeforeJobEnds(t *testing.T) {
	m, dir := liveSteerJob(t)
	claimed := filepath.Join(dir, jobstore.InboxDir, SteerClaimedDir)
	steerAfterWrite = func(path string) {
		if err := os.MkdirAll(claimed, 0o700); err != nil {
			t.Error(err)
		}
		if err := os.Rename(path, filepath.Join(claimed, filepath.Base(path))); err != nil {
			t.Error(err)
		}
		if err := m.store.WriteExitCode("steer-live", 0); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { steerAfterWrite = nil })

	ack, err := m.Steer("steer-live", "hi", "")
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if ack.MessageID == "" {
		t.Fatalf("ack = %+v", ack)
	}
	p, d, err := m.SteerState("steer-live")
	if err != nil || p != 0 || d != 1 {
		t.Fatalf("SteerState = %d, %d, %v; want 0, 1, nil", p, d, err)
	}
}
