package manager

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/proc"
)

// TestStartJobRejectsUnusableWorkspace: a cwd or --add-dir that is missing or is
// a file is refused before anything is spawned, naming the offending path and
// the fault, and no job directory is left behind. Before the check, a missing
// cwd made the exec fail with exit 127 and the job reported a bad agy path.
func TestStartJobRejectsUnusableWorkspace(t *testing.T) {
	if !proc.Supported {
		t.Skip("job supervision is not implemented on this platform")
	}
	root := t.TempDir()
	missing := filepath.Join(root, "no-such-dir")
	file := filepath.Join(root, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(root, "good")
	if err := os.Mkdir(good, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		req  StartRequest
		want string
	}{
		{"cwd missing", StartRequest{Cwd: missing}, "cwd does not exist: " + missing},
		{"cwd is a file", StartRequest{Cwd: file}, "cwd is not a directory: " + file},
		{"add-dir missing", StartRequest{Cwd: good, Dirs: []string{missing}}, "add-dir does not exist: " + missing},
		{"add-dir is a file", StartRequest{Cwd: good, Dirs: []string{file}}, "add-dir is not a directory: " + file},
		{"relative add-dir resolves against cwd", StartRequest{Cwd: good, Dirs: []string{"nope"}}, "add-dir does not exist: nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newManager(t, managerOpts{agyPath: filepath.Join(root, "agy-never-run")})
			tc.req.Prompt = "hi"
			_, err := m.StartJob(tc.req)
			if err == nil {
				t.Fatal("StartJob accepted an unusable workspace")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
			ids, lerr := m.store.List()
			if lerr != nil {
				t.Fatalf("list jobs: %v", lerr)
			}
			if len(ids) != 0 {
				t.Fatalf("a refused start left jobs behind: %v", ids)
			}
		})
	}
}

// TestValidateWorkspaceAccepts: existing directories pass, a relative add-dir is
// resolved against cwd (as agy does) and an empty entry is ignored.
func TestValidateWorkspaceAccepts(t *testing.T) {
	cwd := t.TempDir()
	if err := os.Mkdir(filepath.Join(cwd, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := validateWorkspace(cwd, cwd, []string{other, "sub", ""}); err != nil {
		t.Fatalf("validateWorkspace rejected existing directories: %v", err)
	}
}

// TestStatusExit127NamesMissingCwd: when a job exits 127 and its recorded cwd is
// gone, the failure message names the directory instead of blaming the agy path;
// with an existing cwd the agy-path hint stays. The failure_reason is
// spawn_failed either way (the reason set is closed).
func TestStatusExit127NamesMissingCwd(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		cwd      string
		wantSub  string
		wantHint bool
	}{
		{"missing", filepath.Join(root, "gone"), "cwd does not exist: " + filepath.Join(root, "gone"), false},
		{"not a directory", file, "cwd is not a directory: " + file, false},
		{"fine", root, "check the configured agy path", true},
		{"unrecorded", "", "check the configured agy path", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newManager(t, managerOpts{})
			if _, err := m.store.Create(jobstore.Meta{ID: "j", Cwd: tc.cwd, StartedAt: time.Now(), BootID: readBootID()}); err != nil {
				t.Fatal(err)
			}
			if err := m.store.WriteExitCode("j", jobstore.ExitSpawnFail); err != nil {
				t.Fatal(err)
			}
			st, err := m.Status("j")
			if err != nil {
				t.Fatal(err)
			}
			if st.State != StateFailed || st.FailureReason != ReasonSpawnFailed {
				t.Fatalf("state=%q reason=%q, want failed/spawn_failed", st.State, st.FailureReason)
			}
			if !strings.Contains(st.Error, tc.wantSub) {
				t.Fatalf("error = %q, want it to contain %q", st.Error, tc.wantSub)
			}
			if got := strings.Contains(st.Error, "check the configured agy path"); got != tc.wantHint {
				t.Fatalf("agy-path hint present = %v, want %v (error %q)", got, tc.wantHint, st.Error)
			}
		})
	}
}
