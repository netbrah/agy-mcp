package manager

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
)

// Requests Steer must refuse before it touches the job: an empty or oversized
// message, or a target the hook could never match. The job id is unknown, so a
// validation that is skipped shows up as a not-found error instead of the
// sentinel.
func TestSteerRejectsBadRequests(t *testing.T) {
	m := newManager(t, managerOpts{})
	cases := []struct {
		name, msg, target string
		want              error
	}{
		{"empty", "", "", ErrSteerEmpty},
		{"whitespace only", " \n\t ", "", ErrSteerEmpty},
		{"one byte over the cap", strings.Repeat("a", MaxSteerBytes+1), "", ErrSteerTooLarge},
		{"target with a space", "hi", "conv 1", ErrSteerTarget},
		{"target with a newline", "hi", "conv\n1", ErrSteerTarget},
		{"target too long", "hi", strings.Repeat("c", maxSteerTargetBytes+1), ErrSteerTarget},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.Steer("no-such-job", tc.msg, tc.target)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Steer error = %v, want %v", err, tc.want)
			}
		})
	}
	// Exactly at the cap is allowed through validation; it then fails only on
	// the unknown job.
	_, err := m.Steer("no-such-job", strings.Repeat("a", MaxSteerBytes), "")
	if err == nil || errors.Is(err, ErrSteerTooLarge) {
		t.Fatalf("Steer at exactly %d bytes: err = %v, want a not-found error", MaxSteerBytes, err)
	}
}

func TestSteerUnknownOrInvalidJob(t *testing.T) {
	m := newManager(t, managerOpts{})
	for _, id := range []string{"missing", "../escape", ""} {
		if _, err := m.Steer(id, "hi", ""); err == nil {
			t.Errorf("Steer(%q) = nil error, want one", id)
		}
	}
}

// A terminal job is refused (SPEC.md: steering a terminal job is an error) and
// no inbox is created, so nothing is left pending that no hook will ever claim.
func TestSteerRefusesTerminalJob(t *testing.T) {
	for _, code := range []int{0, 1, jobstore.ExitSIGTERM, jobstore.ExitTimeout} {
		m := newManager(t, managerOpts{})
		meta := jobstore.Meta{ID: "done-job", Cwd: t.TempDir(), StartedAt: time.Now()}
		dir, err := m.store.Create(meta)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		if err := m.store.WriteExitCode(meta.ID, code); err != nil {
			t.Fatalf("write exit code: %v", err)
		}
		_, err = m.Steer(meta.ID, "change course", "")
		if !errors.Is(err, ErrSteerFinished) {
			t.Fatalf("exit %d: Steer error = %v, want ErrSteerFinished", code, err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, jobstore.InboxDir)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("exit %d: inbox exists after a refused steer (stat err %v)", code, statErr)
		}
	}
}

// SteerState counts what the hook's glob would see: *.json files directly in
// inbox/ are pending, those in inbox/claimed/ delivered; temp files and
// subdirectories are neither.
func TestSteerStateCounts(t *testing.T) {
	m := newManager(t, managerOpts{})
	meta := jobstore.Meta{ID: "job-1", Cwd: t.TempDir(), StartedAt: time.Now()}
	dir, err := m.store.Create(meta)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	p, d, err := m.SteerState(meta.ID)
	if err != nil || p != 0 || d != 0 {
		t.Fatalf("no inbox: SteerState = %d, %d, %v; want 0, 0, nil", p, d, err)
	}

	inbox := filepath.Join(dir, jobstore.InboxDir)
	claimed := filepath.Join(inbox, SteerClaimedDir)
	if err := os.MkdirAll(claimed, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		filepath.Join(inbox, "1-a.json"),
		filepath.Join(inbox, "2-b.json"),
		filepath.Join(inbox, ".steer-123.tmp"),
		filepath.Join(inbox, "notes.txt"),
		filepath.Join(claimed, "0-z.json"),
	} {
		if err := os.WriteFile(f, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, d, err = m.SteerState(meta.ID)
	if err != nil || p != 2 || d != 1 {
		t.Fatalf("SteerState = %d, %d, %v; want 2, 1, nil", p, d, err)
	}

	if _, _, err := m.SteerState("missing"); err == nil {
		t.Fatal("SteerState on an unknown job returned no error")
	}
}
