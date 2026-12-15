package manager

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/config"
	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

func TestMain(m *testing.M) {
	// Ensure manager tests never inherit the host's real bot hook env or job dir
	// when spawning test supervisors.
	_ = os.Unsetenv("AGY_BOT_HOOK_ENV")
	_ = os.Unsetenv("AGY_BOT")
	_ = os.Unsetenv("AGY_BOT_HOOK_FROM_ENV")
	_ = os.Unsetenv("AGYBOT_JOB_DIR")
	os.Exit(m.Run())
}

func TestValidateCommand(t *testing.T) {
	for _, valid := range []string{"", CommandSwarm, CommandBoost, CommandTeamwork, CommandGoal, CommandRunWorkflow} {
		if err := validateCommand(valid); err != nil {
			t.Errorf("validateCommand(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{"/swarm", "SWARM", " swarm", "workflow", "plain", "unknown"} {
		err := validateCommand(invalid)
		if err == nil {
			t.Errorf("validateCommand(%q) = nil, want error", invalid)
			continue
		}
		if !strings.Contains(err.Error(), invalid) {
			t.Errorf("validateCommand(%q) error %q does not name the invalid command", invalid, err.Error())
		}
	}
}

func TestEffectivePrompt(t *testing.T) {
	tests := []struct {
		name string
		req  StartRequest
		want string
	}{
		{
			name: "plain unchanged",
			req:  StartRequest{Prompt: "fix the bug"},
			want: "fix the bug",
		},
		{
			name: "plain leading slash stays literal",
			req:  StartRequest{Prompt: "/swarm not a command"},
			want: "/swarm not a command",
		},
		{
			name: "plain ignores skip interview",
			req:  StartRequest{Prompt: "fix the bug", SkipInterview: true},
			want: "fix the bug",
		},
		{
			name: "swarm",
			req:  StartRequest{Command: CommandSwarm, Prompt: "split work"},
			want: "/swarm split work",
		},
		{
			name: "swarm skip interview",
			req:  StartRequest{Command: CommandSwarm, SkipInterview: true, Prompt: "split work"},
			want: "/swarm [skip-interview] split work",
		},
		{
			name: "boost",
			req:  StartRequest{Command: CommandBoost, Prompt: "find the race"},
			want: "/boost find the race",
		},
		{
			name: "boost skip interview",
			req:  StartRequest{Command: CommandBoost, SkipInterview: true, Prompt: "find the race"},
			want: "/boost [skip-interview] find the race",
		},
		{
			name: "teamwork honours skip interview false",
			req:  StartRequest{Command: CommandTeamwork, SkipInterview: false, Prompt: "build milestone"},
			want: "/teamwork build milestone",
		},
		{
			name: "teamwork skip interview true",
			req:  StartRequest{Command: CommandTeamwork, SkipInterview: true, Prompt: "build milestone"},
			want: "/teamwork [skip-interview] build milestone",
		},
		{
			name: "goal",
			req:  StartRequest{Command: CommandGoal, Prompt: "fix every failing test; go test ./... exits 0"},
			want: "/goal fix every failing test; go test ./... exits 0",
		},
		{
			name: "run-workflow",
			req:  StartRequest{Command: CommandRunWorkflow, Prompt: "run steps"},
			want: "/run-workflow run steps",
		},
		{
			name: "run-workflow skip interview",
			req:  StartRequest{Command: CommandRunWorkflow, SkipInterview: true, Prompt: "run steps"},
			want: "/run-workflow [skip-interview] run steps",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := effectivePrompt(tt.req); got != tt.want {
				t.Fatalf("effectivePrompt(%+v) = %q, want %q", tt.req, got, tt.want)
			}
		})
	}
}

func TestBuildAgyArgsModes(t *testing.T) {
	t.Run("plain unchanged", func(t *testing.T) {
		got := buildAgyArgs(StartRequest{Prompt: "hello", Timeout: time.Minute})
		want := []string{
			"--dangerously-skip-permissions",
			"--print-timeout", "1m0s",
			"--output-format", "stream-json",
			"--disable-slash-commands",
			"-p", "hello",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("buildAgyArgs plain = %q, want %q", got, want)
		}
	})

	t.Run("plain with disable memory", func(t *testing.T) {
		got := buildAgyArgs(StartRequest{Prompt: "hello", DisableMemory: true, Timeout: time.Minute})
		want := []string{
			"--dangerously-skip-permissions",
			"--print-timeout", "1m0s",
			"--output-format", "stream-json",
			"--disable-slash-commands",
			"--disable-memory",
			"-p", "hello",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("buildAgyArgs plain+disable-memory = %q, want %q", got, want)
		}
	})

	for _, cmd := range []string{CommandSwarm, CommandBoost, CommandTeamwork, CommandGoal, CommandRunWorkflow} {
		for _, skip := range []bool{false, true} {
			name := cmd
			wantPrompt := "/" + cmd + " do the task"
			if skip {
				name += "+skip-interview"
				wantPrompt = "/" + cmd + " [skip-interview] do the task"
			}
			t.Run(name, func(t *testing.T) {
				got := buildAgyArgs(StartRequest{
					Command:       cmd,
					SkipInterview: skip,
					Prompt:        "do the task",
					HookEnv:       "/tmp/bot.env",
					Timeout:       time.Minute,
				})
				if slices.Contains(got, disableSlashCommandsFlag) {
					t.Fatalf("command %q must omit %s, got %q", cmd, disableSlashCommandsFlag, got)
				}
				if slices.Contains(got, disableMemoryFlag) {
					t.Fatalf("DisableMemory=false must omit %s, got %q", disableMemoryFlag, got)
				}
				if slices.Contains(got, "/tmp/bot.env") {
					t.Fatalf("HookEnv must not be passed as an agy CLI arg, got %q", got)
				}
				if len(got) < 2 || got[len(got)-2] != promptFlag || got[len(got)-1] != wantPrompt {
					t.Fatalf("args must end with [-p %q], got %q", wantPrompt, got)
				}
			})
		}
	}

	t.Run("command with mode plan and disable memory", func(t *testing.T) {
		got := buildAgyArgs(StartRequest{
			Command:       CommandTeamwork,
			SkipInterview: true,
			Mode:          "plan",
			DisableMemory: true,
			Prompt:        "design system",
			Timeout:       2 * time.Minute,
		})
		want := []string{
			"--dangerously-skip-permissions",
			"--print-timeout", "2m0s",
			"--output-format", "stream-json",
			"--mode", "plan",
			"--disable-memory",
			"-p", "/teamwork [skip-interview] design system",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("buildAgyArgs command+plan+disable-memory = %q, want %q", got, want)
		}
	})
}

func TestValidateHookEnv(t *testing.T) {
	dir := t.TempDir()
	regFile := filepath.Join(dir, "bot.env")
	if err := os.WriteFile(regFile, []byte("BOT=test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := validateHookEnv(""); err != nil {
		t.Errorf("validateHookEnv(\"\") = %v, want nil", err)
	}
	if err := validateHookEnv(regFile); err != nil {
		t.Errorf("validateHookEnv(%q) = %v, want nil", regFile, err)
	}

	tests := []struct {
		name    string
		path    string
		wantSub string
	}{
		{"relative path", "bot.env", "absolute"},
		{"relative nested path", filepath.Join("sub", "bot.env"), "absolute"},
		{"nonexistent file", filepath.Join(dir, "missing.env"), "hook_env"},
		{"directory", dir, "regular file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateHookEnv(tt.path)
			if err == nil {
				t.Fatalf("validateHookEnv(%q) = nil, want error", tt.path)
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("validateHookEnv(%q) = %v, want substring %q", tt.path, err, tt.wantSub)
			}
		})
	}
}

func TestStartJobRejectsInvalidCommandAndHookEnv(t *testing.T) {
	dir := t.TempDir()
	m := New(config.Config{
		StateDir:       testutil.StateDir(t),
		MaxConcurrency: 2,
		DefaultTimeout: time.Minute,
	})

	cases := []struct {
		name string
		req  StartRequest
	}{
		{
			name: "invalid command",
			req:  StartRequest{Prompt: "hi", Cwd: dir, Command: "bogus"},
		},
		{
			name: "slash-prefixed command",
			req:  StartRequest{Prompt: "hi", Cwd: dir, Command: "/swarm"},
		},
		{
			name: "relative hook env",
			req:  StartRequest{Prompt: "hi", Cwd: dir, HookEnv: "relative.env"},
		},
		{
			name: "missing hook env",
			req:  StartRequest{Prompt: "hi", Cwd: dir, HookEnv: filepath.Join(dir, "missing.env")},
		},
		{
			name: "directory hook env",
			req:  StartRequest{Prompt: "hi", Cwd: dir, HookEnv: dir},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := m.StartJob(tc.req); err == nil {
				t.Fatalf("StartJob(%s) succeeded, want error", tc.name)
			}
		})
	}
	ids, err := m.store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("rejected StartJob calls created jobs %v, want none", ids)
	}
}

func TestSameRequestKeylessRefusesForkFields(t *testing.T) {
	base := StartRequest{Prompt: "review", Cwd: "/repo", Timeout: time.Minute}
	legacyMeta := jobstore.Meta{
		ID:   "j",
		Cwd:  base.Cwd,
		Args: buildAgyArgs(base),
	}
	if !sameRequest(legacyMeta, base, buildAgyArgs(base)) {
		t.Fatal("baseline keyless match failed")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*StartRequest)
	}{
		{"command", func(r *StartRequest) { r.Command = CommandBoost }},
		{"skip_interview", func(r *StartRequest) { r.SkipInterview = true }},
		{"hook_env", func(r *StartRequest) { r.HookEnv = "/tmp/bot.env" }},
		{"disable_memory", func(r *StartRequest) { r.DisableMemory = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := base
			tc.mutate(&req)
			if sameRequest(legacyMeta, req, buildAgyArgs(req)) {
				t.Fatalf("keyless legacy job matched request with %s set", tc.name)
			}
		})
	}
}
