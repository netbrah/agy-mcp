//go:build linux || darwin

package manager

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

func TestValidateHookEnvPOSIX(t *testing.T) {
	dir := t.TempDir()
	regFile := filepath.Join(dir, "real.env")
	if err := os.WriteFile(regFile, []byte("BOT=alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("symlink to regular file", func(t *testing.T) {
		link := filepath.Join(dir, "link.env")
		if err := os.Symlink(regFile, link); err != nil {
			t.Fatal(err)
		}
		if err := validateHookEnv(link); err != nil {
			t.Fatalf("validateHookEnv(symlink to regular) = %v, want nil", err)
		}
	})

	t.Run("dangling symlink", func(t *testing.T) {
		dangling := filepath.Join(dir, "dangling.env")
		if err := os.Symlink(filepath.Join(dir, "gone.env"), dangling); err != nil {
			t.Fatal(err)
		}
		if err := validateHookEnv(dangling); err == nil {
			t.Fatal("validateHookEnv(dangling symlink) = nil, want error")
		}
	})

	t.Run("fifo rejected without blocking", func(t *testing.T) {
		fifo := filepath.Join(dir, "pipe.env")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		err := validateHookEnv(fifo)
		if err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("validateHookEnv(fifo) = %v, want regular file error", err)
		}
	})

	t.Run("unreadable regular file", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses 0000 read permissions")
		}
		unreadable := filepath.Join(dir, "secret.env")
		if err := os.WriteFile(unreadable, []byte("SECRET=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unreadable, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })

		err := validateHookEnv(unreadable)
		if err == nil || !strings.Contains(err.Error(), "not readable") {
			t.Fatalf("validateHookEnv(unreadable) = %v, want not readable error", err)
		}
	})
}

func TestStartJobPersistsCommandAndHookEnv(t *testing.T) {
	agy := testutil.WriteFakeAgy(t, testutil.FakeAgy{Stdout: "done", Sleep: 30 * time.Second})
	m := newManager(t, managerOpts{
		agyPath:        agy,
		supervisorExe:  testutil.WriteFakeSupervisor(t, testutil.FakeSupervisor{AgyPath: agy}),
		defaultTimeout: time.Minute,
		maxConcurrency: 4,
		withCacheFile:  true,
	})

	hookEnv := filepath.Join(t.TempDir(), "bot.env")
	if err := os.WriteFile(hookEnv, []byte("BOT=alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	job, err := m.StartJob(StartRequest{
		Prompt:        "build feature",
		Cwd:           t.TempDir(),
		Mode:          "plan",
		Command:       CommandTeamwork,
		SkipInterview: true,
		HookEnv:       hookEnv,
		DisableMemory: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	defer killJob(t, m, job.ID)

	meta, err := m.store.Load(job.ID)
	if err != nil {
		t.Fatalf("store.Load(%s): %v", job.ID, err)
	}
	if meta.Command != CommandTeamwork {
		t.Errorf("meta.Command = %q, want %q", meta.Command, CommandTeamwork)
	}
	if meta.HookEnv != hookEnv {
		t.Errorf("meta.HookEnv = %q, want %q", meta.HookEnv, hookEnv)
	}
	if meta.Prompt != "build feature" {
		t.Errorf("meta.Prompt = %q, want raw prompt %q", meta.Prompt, "build feature")
	}
	if slices.Contains(meta.Args, disableSlashCommandsFlag) {
		t.Errorf("meta.Args contains %s for command run: %q", disableSlashCommandsFlag, meta.Args)
	}
	if !slices.Contains(meta.Args, disableMemoryFlag) {
		t.Errorf("meta.Args missing %s: %q", disableMemoryFlag, meta.Args)
	}
	wantPrompt := "/teamwork [skip-interview] build feature"
	if len(meta.Args) < 2 || meta.Args[len(meta.Args)-2] != promptFlag || meta.Args[len(meta.Args)-1] != wantPrompt {
		t.Errorf("meta.Args must end with [-p %q], got %q", wantPrompt, meta.Args)
	}
}

func TestUsageProbeInvokesUsageSubcommand(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := filepath.Join(dir, "agy")
	const sample = `{"conversation_id":"","status":"SUCCESS","response":"...","num_turns":0,"command":{"name":"usage","data":{"description":"...","groups":[{"name":"Gemini Models","description":"Models within this group: Gemini 4 Neon, ...","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.74,"reset_time":"2026-12-16T17:11:53Z"},{"id":"gemini-5h","window":"5h","remaining_fraction":0.98,"reset_time":"2026-12-14T11:45:31Z"}]},{"name":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5, Claude Sonnet 5.5","buckets":[{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.46,"reset_time":"2026-12-16T17:50:36Z"},{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}`
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then echo 1.9.9; exit 0; fi\n" +
		"printf '%s\\n' \"$@\" > " + argsFile + "\n" +
		"printf '%s\\n' '" + sample + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	m := newManager(t, managerOpts{agyPath: script})
	snap, err := m.Usage(t.Context(), time.Minute)
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read recorded args: %v", err)
	}
	gotArgs := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	wantArgs := []string{"usage", "--json"}
	if !slices.Equal(gotArgs, wantArgs) {
		t.Fatalf("agy argv = %q, want %q", gotArgs, wantArgs)
	}
	if len(snap.Groups) != 2 || len(snap.Groups[0].Buckets) != 2 || len(snap.Groups[1].Buckets) != 2 {
		t.Fatalf("snapshot groups = %+v, want 2 groups with 2 buckets each", snap.Groups)
	}
	if snap.Groups[0].Buckets[0].ID != "gemini-weekly" || snap.Groups[0].Buckets[0].RemainingFraction != 0.74 {
		t.Errorf("first bucket = %+v", snap.Groups[0].Buckets[0])
	}
	if snap.Groups[1].Buckets[1].ID != "3p-5h" || snap.Groups[1].Buckets[1].RemainingFraction != 1 || !snap.Groups[1].Buckets[1].ResetTime.IsZero() {
		t.Errorf("last bucket = %+v", snap.Groups[1].Buckets[1])
	}
}
