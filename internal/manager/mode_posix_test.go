//go:build linux || darwin

package manager

import (
	"fmt"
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

	t.Run("symlink to directory", func(t *testing.T) {
		dirLink := filepath.Join(dir, "dirlink.env")
		if err := os.Symlink(dir, dirLink); err != nil {
			t.Fatal(err)
		}
		err := validateHookEnv(dirLink)
		if err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("validateHookEnv(symlink to dir) = %v, want regular file error", err)
		}
	})

	t.Run("device file", func(t *testing.T) {
		err := validateHookEnv("/dev/null")
		if err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("validateHookEnv(/dev/null) = %v, want regular file error", err)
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

	t.Run("group readable file", func(t *testing.T) {
		loose := filepath.Join(dir, "loose.env")
		if err := os.WriteFile(loose, []byte("WEBHOOK_SECRET=s\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := validateHookEnv(loose)
		if err == nil || !strings.Contains(err.Error(), "mode 600") {
			t.Fatalf("validateHookEnv(loose) = %v, want a mode 600 error", err)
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
	if i := slices.Index(meta.Args, modeFlag); i < 0 || i+1 >= len(meta.Args) || meta.Args[i+1] != "plan" {
		t.Errorf("meta.Args missing %s plan: %q", modeFlag, meta.Args)
	}
	wantPrompt := "/teamwork [skip-interview] build feature"
	if len(meta.Args) < 2 || meta.Args[len(meta.Args)-2] != promptFlag || meta.Args[len(meta.Args)-1] != wantPrompt {
		t.Errorf("meta.Args must end with [-p %q], got %q", wantPrompt, meta.Args)
	}
}

func TestStartJobIdempotencyWithModeFields(t *testing.T) {
	agy := testutil.WriteFakeAgy(t, testutil.FakeAgy{Stdout: "done", Sleep: 30 * time.Second})
	m := newManager(t, managerOpts{
		agyPath:        agy,
		supervisorExe:  testutil.WriteFakeSupervisor(t, testutil.FakeSupervisor{AgyPath: agy}),
		defaultTimeout: time.Minute,
		maxConcurrency: 4,
		withCacheFile:  true,
	})

	envDir := t.TempDir()
	hookEnvA := filepath.Join(envDir, "a.env")
	hookEnvB := filepath.Join(envDir, "b.env")
	for _, p := range []string{hookEnvA, hookEnvB} {
		if err := os.WriteFile(p, []byte("BOT=alpha\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	base := StartRequest{
		Prompt:         "split work",
		Cwd:            t.TempDir(),
		IdempotencyKey: "mode-idem-1",
		Command:        CommandSwarm,
		SkipInterview:  true,
		HookEnv:        hookEnvA,
		DisableMemory:  true,
	}
	first, err := m.StartJob(base)
	if err != nil {
		t.Fatalf("first StartJob: %v", err)
	}
	defer killJob(t, m, first.ID)

	replay, err := m.StartJob(base)
	if err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	if replay.ID != first.ID {
		t.Fatalf("replay job ID = %s, want %s", replay.ID, first.ID)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*StartRequest)
	}{
		{"different command", func(r *StartRequest) { r.Command = CommandBoost }},
		{"different skip_interview", func(r *StartRequest) { r.SkipInterview = false }},
		{"different hook_env", func(r *StartRequest) { r.HookEnv = hookEnvB }},
		{"different disable_memory", func(r *StartRequest) { r.DisableMemory = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := base
			tc.mutate(&req)
			if _, err := m.StartJob(req); err == nil {
				t.Fatalf("StartJob(%s) with same idempotency_key succeeded, want conflict error", tc.name)
			}
		})
	}
}

func TestUsageProbeInvokesUsageSubcommand(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := filepath.Join(dir, "agy")
	const sample = `{"conversation_id":"","status":"SUCCESS","response":"...","num_turns":0,"command":{"name":"usage","data":{"description":"...","groups":[{"name":"Gemini Models","description":"Models within this group: Gemini 4 Neon, ...","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.74,"reset_time":"2026-12-16T17:11:53Z"},{"id":"gemini-5h","window":"5h","remaining_fraction":0.98,"reset_time":"2026-12-14T11:45:31Z"}]},{"name":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5, Claude Sonnet 5.5","buckets":[{"id":"3p-weekly","window":"weekly","remaining_fraction":0.46,"reset_time":"2026-12-16T17:50:36Z"},{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}`
	body := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 1.9.9; exit 0; fi\nprintf '%%s\\n' \"$@\" > %q\nprintf '%%s\\n' '%s'\n", argsFile, sample)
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
	if snap.Groups[1].Buckets[0].ID != "3p-weekly" || snap.Groups[1].Buckets[0].Name != "" || snap.Groups[1].Buckets[0].RemainingFraction != 0.46 {
		t.Errorf("3p-weekly bucket = %+v", snap.Groups[1].Buckets[0])
	}
	if snap.Groups[1].Buckets[1].ID != "3p-5h" || snap.Groups[1].Buckets[1].RemainingFraction != 1 || !snap.Groups[1].Buckets[1].ResetTime.IsZero() {
		t.Errorf("last bucket = %+v", snap.Groups[1].Buckets[1])
	}
}
