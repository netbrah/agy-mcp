package mcptools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tphakala/agy-mcp/v2/internal/config"
	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

func TestMain(m *testing.M) {
	// Never inherit real bot webhook/job env vars into tests so a test run
	// cannot touch or post to a live webhook.
	_ = os.Unsetenv(envBotHookEnv)
	_ = os.Unsetenv("AGY_BOT")
	_ = os.Unsetenv("AGY_BOT_HOOK_FROM_ENV")
	_ = os.Unsetenv("AGYBOT_JOB_DIR")
	os.Exit(m.Run())
}

// writeCancellableSupervisor writes a POSIX shell supervisor stand-in that
// handles SIGTERM like the real supervisor: it arms the TERM/INT trap and
// starts its sleeping child FIRST, then atomically writes progress.json so
// observing progress.json proves the trap is armed. On SIGTERM it kills the
// child and atomically writes ExitSIGTERM (143) to exit_code.
func writeCancellableSupervisor(t *testing.T, convID string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-csup")
	var sb strings.Builder
	sb.WriteString("#!/usr/bin/env bash\n")
	if runtime.GOOS == "linux" {
		sb.WriteString("printf '%s' \"${0##*/}\" > /proc/$$/comm\n")
	}
	sb.WriteString("dir=\"$2\"\n")
	sb.WriteString("child=\"\"\n")
	fmt.Fprintf(&sb,
		"trap '[ -n \"$child\" ] && kill \"$child\" 2>/dev/null; [ -n \"$child\" ] && wait \"$child\" 2>/dev/null; printf %d > \"$dir/%s.tmp\" && mv \"$dir/%s.tmp\" \"$dir/%s\"; exit 0' TERM INT\n",
		jobstore.ExitSIGTERM, jobstore.ExitCodeFile, jobstore.ExitCodeFile, jobstore.ExitCodeFile)
	sb.WriteString("sleep 30 &\nchild=$!\n")
	progressPayload := `{"updated_at":"2026-01-01T00:00:00Z"}`
	if convID != "" {
		progressPayload = fmt.Sprintf(`{"conversation_id":%q,"updated_at":"2026-01-01T00:00:00Z"}`, convID)
	}
	fmt.Fprintf(&sb,
		"printf '%%s' %q > \"$dir/%s.tmp\" && mv \"$dir/%s.tmp\" \"$dir/%s\"\n",
		progressPayload, jobstore.ProgressFile, jobstore.ProgressFile, jobstore.ProgressFile)
	sb.WriteString("wait \"$child\"\n")
	fmt.Fprintf(&sb,
		"printf 0 > \"$dir/%s.tmp\" && mv \"$dir/%s.tmp\" \"$dir/%s\"\n",
		jobstore.ExitCodeFile, jobstore.ExitCodeFile, jobstore.ExitCodeFile)
	if err := os.WriteFile(path, []byte(sb.String()), 0o755); err != nil {
		t.Fatalf("write cancellable supervisor: %v", err)
	}
	return path
}

// waitForSupervisorArmed waits until writeCancellableSupervisor has published
// progress.json, which happens strictly after the SIGTERM trap is armed and
// the sleeping child is started.
func waitForSupervisorArmed(t *testing.T, stateDir, jobID string, timeout time.Duration) {
	t.Helper()
	dir, err := jobstore.New(stateDir).Dir(jobID)
	if err != nil {
		t.Fatalf("dir for job %s: %v", jobID, err)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, ok := jobstore.ReadProgressDir(dir); ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %s supervisor did not arm SIGTERM trap within %s", jobID, timeout)
}

func newSubagentTestManager(t *testing.T, fake testutil.FakeAgy, adjust func(*config.Config)) (*manager.Manager, string) {
	t.Helper()
	if fake.ConversationID == "" && !fake.NoConversationID {
		fake.ConversationID = "subagent-conv-1234"
	}
	agy := testutil.WriteFakeAgy(t, fake)
	cachePath := filepath.Join(t.TempDir(), "last_conversations.json")
	if err := os.WriteFile(cachePath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sup := testutil.WriteFakeSupervisor(t, testutil.FakeSupervisor{AgyPath: agy, Agy: &fake})
	stateDir := testutil.StateDir(t)
	cfg := config.Config{
		AgyPath:               agy,
		SupervisorExe:         sup,
		StateDir:              stateDir,
		DefaultTimeout:        time.Minute,
		MaxConcurrency:        4,
		ConversationCacheFile: cachePath,
	}
	if adjust != nil {
		adjust(&cfg)
	}
	return manager.New(cfg), stateDir
}

func waitForJobExit(t *testing.T, stateDir, jobID string, timeout time.Duration) {
	t.Helper()
	store := jobstore.New(stateDir)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, ok := store.ExitCode(jobID); ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("job %s did not write exit_code sentinel within %s", jobID, timeout)
}

func stopAndWaitJob(t *testing.T, mgr *manager.Manager, stateDir, jobID string) {
	t.Helper()
	if err := mgr.Cancel(jobID); err != nil {
		t.Errorf("cancel job %s: %v", jobID, err)
	}
	waitForJobExit(t, stateDir, jobID, 5*time.Second)
}

func assertSubagentNumber(t *testing.T, m map[string]any, key string, want json.Number) {
	t.Helper()
	if got := m[key]; got != want {
		t.Errorf("%s = %v (%T), want %v (%T)", key, got, got, want, want)
	}
}

func stageJob(t *testing.T, stateDir string, meta jobstore.Meta, exitCode *int) string {
	t.Helper()
	if meta.AgyPath == "" {
		meta.AgyPath = "/bin/agy"
	}
	if meta.StartedAt.IsZero() {
		meta.StartedAt = time.Now().UTC().Add(-10 * time.Second)
	}
	store := jobstore.New(stateDir)
	dir, err := store.Create(meta)
	if err != nil {
		t.Fatalf("create staged job %s: %v", meta.ID, err)
	}
	if exitCode != nil {
		if err := store.WriteExitCode(meta.ID, *exitCode); err != nil {
			t.Fatalf("write exit code for %s: %v", meta.ID, err)
		}
	}
	return dir
}

// TestSubagentToolsRegistrationAndSchemas pins the exact verbatim descriptions
// from SPEC.md lines 34-38, tool titles, annotations, and jsonschema property
// descriptions for all four subagent tools.
func TestSubagentToolsRegistrationAndSchemas(t *testing.T) {
	t.Parallel()
	tools := listRegisteredTools(t)
	byName := make(map[string]*mcp.Tool, len(tools))
	for _, tool := range tools {
		byName[tool.Name] = tool
	}

	wantTools := map[string]struct {
		desc string
		ann  mcp.ToolAnnotations
	}{
		toolAgyStart: {
			desc: "Start an Antigravity (agy) agent in the background and return its job_id at once. The bot that owns hook_env is woken when the job finishes (a done or failed webhook), so do not poll; use agy_check only to diagnose a stall. host: bot (default; this machine) | mac (refused here: run agy-sub start through the Mac shell) | remote (not implemented yet). mode: plain (default; prompt sent literally) | boost (hard rather than broad: root-cause debugging, race conditions, algorithms, tightly coupled refactors; paid plans) | swarm (broad work that splits cleanly across files, packages, test suites or questions; named workers and a verifier on a shared board; uses quota much faster than one conversation) | teamwork (hours-to-days, multi-milestone projects; starts with [skip-interview] because nobody can answer the interview headless) | goal (long-running objective; agy keeps working until it has verified every deliverable, so state explicit, checkable completion criteria; no iteration cap; no skip_interview needed) | workflow (many independent pieces or staged steps driven by a short Python script; parallel() cancels the rest when one item fails). prompt: the whole task; the agent cannot see your conversation. cwd: absolute directory. model: an id from agy_list kind=models. effort: low|medium|high|xhigh (xhigh only on Neon and Hydrogen). resume: a job_id or conversation_id to continue with its context kept. hook_env: the bot's env file; defaults to the server's AGY_BOT_HOOK_ENV. priority, json_schema, timeout, agent, sandbox, isolated: as in agy_run.",
			ann:  mcp.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(true)},
		},
		toolAgyCheck: {
			desc: "Status of one job: state (running|done|failed|cancelled), host, mode, conversation_id, elapsed, the last 10 progress events (tool steps, worker stops, steers), pending steer count, and the result once done. For diagnosing stalls; completion wakes you without it.",
			ann:  mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
		},
		toolAgyStop: {
			desc: "Stop one job (job_id) or every running job (all=true). Kills the agy process tree; partial output stays readable in agy_check.",
			ann:  mcp.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
		},
		toolAgyList: {
			desc: "kind=jobs (newest first, running first) | models (ids with effort variants and quota pool) | agents (for cwd) | sessions (resumable conversations).",
			ann:  mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(true)},
		},
	}

	for name, want := range wantTools {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool, ok := byName[name]
			if !ok {
				t.Fatalf("tool %q is not registered", name)
			}
			if strings.TrimSpace(tool.Title) == "" {
				t.Error("tool has empty title")
			}
			if tool.Description != want.desc {
				t.Errorf("description mismatch:\ngot:  %q\nwant: %q", tool.Description, want.desc)
			}
			if tool.Annotations == nil {
				t.Fatal("tool has nil annotations")
			}
			if tool.Annotations.ReadOnlyHint != want.ann.ReadOnlyHint {
				t.Errorf("ReadOnlyHint = %v, want %v", tool.Annotations.ReadOnlyHint, want.ann.ReadOnlyHint)
			}
			if tool.Annotations.IdempotentHint != want.ann.IdempotentHint {
				t.Errorf("IdempotentHint = %v, want %v", tool.Annotations.IdempotentHint, want.ann.IdempotentHint)
			}
			if !eqBoolPtr(tool.Annotations.DestructiveHint, want.ann.DestructiveHint) {
				t.Errorf("DestructiveHint = %s, want %s", fmtHint(tool.Annotations.DestructiveHint), fmtHint(want.ann.DestructiveHint))
			}
			if !eqBoolPtr(tool.Annotations.OpenWorldHint, want.ann.OpenWorldHint) {
				t.Errorf("OpenWorldHint = %s, want %s", fmtHint(tool.Annotations.OpenWorldHint), fmtHint(want.ann.OpenWorldHint))
			}
			assertPropertiesDescribed(t, "input", tool.InputSchema)
			assertPropertiesDescribed(t, "output", tool.OutputSchema)
		})
	}
}

func TestStartInputHostValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		host    string
		wantErr []string
	}{
		{name: "empty defaults to bot", host: ""},
		{name: "explicit bot", host: "bot"},
		{name: "mac refused with agy-sub guidance", host: "mac", wantErr: []string{"agy-sub start", "Mac shell"}},
		{name: "remote not implemented", host: "remote", wantErr: []string{"not implemented"}},
		{name: "unknown host rejected", host: "laptop", wantErr: []string{"invalid host", "laptop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := startInput{Prompt: "do work", Host: tc.host}.toStartRequest(nil)
			if len(tc.wantErr) == 0 {
				if err != nil {
					t.Fatalf("host %q unexpected error: %v", tc.host, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("host %q accepted, want error containing %v", tc.host, tc.wantErr)
			}
			for _, sub := range tc.wantErr {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("err = %q, want substring %q", err.Error(), sub)
				}
			}
		})
	}
}

func TestStartInputModeMappingAndSkipInterviewDefaults(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for _, tc := range []struct {
		name        string
		mode        string
		skipIn      *bool
		wantMode    string
		wantCommand string
		wantSkip    bool
		wantErr     bool
	}{
		{name: "empty maps to plain", mode: "", wantMode: "plain", wantCommand: "", wantSkip: false},
		{name: "plain", mode: "plain", wantMode: "plain", wantCommand: "", wantSkip: false},
		{name: "boost", mode: "boost", wantMode: "boost", wantCommand: "boost", wantSkip: false},
		{name: "swarm", mode: "swarm", wantMode: "swarm", wantCommand: "swarm", wantSkip: false},
		{name: "teamwork defaults skip_interview true", mode: "teamwork", wantMode: "teamwork", wantCommand: "teamwork", wantSkip: true},
		{name: "teamwork explicit skip_interview false", mode: "teamwork", skipIn: &no, wantMode: "teamwork", wantCommand: "teamwork", wantSkip: false},
		{name: "swarm explicit skip_interview true", mode: "swarm", skipIn: &yes, wantMode: "swarm", wantCommand: "swarm", wantSkip: true},
		{name: "goal", mode: "goal", wantMode: "goal", wantCommand: "goal", wantSkip: false},
		{name: "workflow maps to run-workflow", mode: "workflow", wantMode: "workflow", wantCommand: "run-workflow", wantSkip: false},
		{name: "unknown mode rejected", mode: "parallel", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req, mode, err := startInput{Prompt: "task", Mode: tc.mode, SkipInterview: tc.skipIn}.toStartRequest(nil)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "invalid mode") {
					t.Fatalf("err = %v, want invalid mode error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if mode != tc.wantMode {
				t.Errorf("mode = %q, want %q", mode, tc.wantMode)
			}
			if req.Command != tc.wantCommand {
				t.Errorf("Command = %q, want %q", req.Command, tc.wantCommand)
			}
			if req.SkipInterview != tc.wantSkip {
				t.Errorf("SkipInterview = %v, want %v", req.SkipInterview, tc.wantSkip)
			}
		})
	}
}

func TestStartInputDisableMemoryAndFieldValidation(t *testing.T) {
	t.Parallel()
	yes, no := true, false

	// Default disable_memory is true.
	req, _, err := startInput{Prompt: "task"}.toStartRequest(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !req.DisableMemory {
		t.Error("DisableMemory defaulted to false, want true")
	}

	// Explicit false disables it; explicit true keeps it on.
	reqFalse, _, err := startInput{Prompt: "task", DisableMemory: &no}.toStartRequest(nil)
	if err != nil || reqFalse.DisableMemory {
		t.Fatalf("explicit false: DisableMemory=%v err=%v", reqFalse.DisableMemory, err)
	}
	reqTrue, _, err := startInput{Prompt: "task", DisableMemory: &yes}.toStartRequest(nil)
	if err != nil || !reqTrue.DisableMemory {
		t.Fatalf("explicit true: DisableMemory=%v err=%v", reqTrue.DisableMemory, err)
	}

	// Empty prompt rejected.
	if _, _, err := (startInput{Prompt: "   "}).toStartRequest(nil); err == nil || !strings.Contains(err.Error(), "prompt") {
		t.Fatalf("blank prompt err = %v, want prompt required", err)
	}

	// Invalid effort, priority, and timeout rejected.
	if _, _, err := (startInput{Prompt: "x", Effort: "max"}).toStartRequest(nil); err == nil || !strings.Contains(err.Error(), "invalid effort") {
		t.Fatalf("bad effort err = %v", err)
	}
	if _, _, err := (startInput{Prompt: "x", Priority: "urgent"}).toStartRequest(nil); err == nil || !strings.Contains(err.Error(), "invalid priority") {
		t.Fatalf("bad priority err = %v", err)
	}
	if _, _, err := (startInput{Prompt: "x", Timeout: "100h"}).toStartRequest(nil); err == nil || !strings.Contains(err.Error(), "maximum") {
		t.Fatalf("excessive timeout err = %v", err)
	}
	if _, _, err := (startInput{Prompt: "x", Timeout: "-5s"}).toStartRequest(nil); err == nil || !strings.Contains(err.Error(), "invalid timeout") {
		t.Fatalf("negative timeout err = %v", err)
	}

	// Valid options pass through.
	full, _, err := startInput{
		Prompt:     "solve",
		Cwd:        "/tmp/repo",
		Model:      "gemini-4-neon-high",
		Effort:     "xhigh",
		Priority:   "optional",
		JSONSchema: `{"type":"object"}`,
		Timeout:    "15m",
		Agent:      "reviewer",
		Sandbox:    true,
		Isolated:   true,
	}.toStartRequest(nil)
	if err != nil {
		t.Fatalf("valid full input rejected: %v", err)
	}
	if full.Cwd != "/tmp/repo" || full.Model != "gemini-4-neon-high" || full.Effort != "xhigh" ||
		full.Priority != manager.PriorityOptional || full.JSONSchema != `{"type":"object"}` ||
		full.Timeout != 15*time.Minute || full.Agent != "reviewer" || !full.Sandbox || !full.Isolated {
		t.Errorf("pass-through mismatch: %+v", full)
	}
}

func TestStartInputHookEnvDefault(t *testing.T) {
	defaultEnv := filepath.Join(t.TempDir(), "default.env")
	customEnv := filepath.Join(t.TempDir(), "custom.env")
	t.Setenv(envBotHookEnv, defaultEnv)

	reqDefault, _, err := startInput{Prompt: "task"}.toStartRequest(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reqDefault.HookEnv != defaultEnv {
		t.Errorf("HookEnv = %q, want env default %q", reqDefault.HookEnv, defaultEnv)
	}

	reqOverride, _, err := startInput{Prompt: "task", HookEnv: customEnv}.toStartRequest(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reqOverride.HookEnv != customEnv {
		t.Errorf("HookEnv = %q, want explicit override %q", reqOverride.HookEnv, customEnv)
	}
}

func TestStartInputResumeResolution(t *testing.T) {
	t.Parallel()
	stateDir := testutil.StateDir(t)
	mgr := manager.New(config.Config{StateDir: stateDir, MaxConcurrency: 4, DefaultTimeout: time.Minute})
	zero := 0

	// Job with conversation_id in meta.
	stageJob(t, stateDir, jobstore.Meta{
		ID:             "job-with-meta-conv",
		ConversationID: "conv-from-meta",
	}, &zero)

	// Job with conversation_id only in progress.json (fresh run).
	progDir := stageJob(t, stateDir, jobstore.Meta{
		ID: "job-with-progress-conv",
	}, &zero)
	if err := jobstore.WriteProgressDir(progDir, jobstore.Progress{ConversationID: "conv-from-progress"}); err != nil {
		t.Fatal(err)
	}

	// Job with no conversation_id yet.
	stageJob(t, stateDir, jobstore.Meta{
		ID: "job-no-conv",
	}, &zero)

	t.Run("resolves job_id from meta", func(t *testing.T) {
		t.Parallel()
		req, _, err := startInput{Prompt: "continue", Resume: "job-with-meta-conv"}.toStartRequest(mgr)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if req.ConversationID != "conv-from-meta" {
			t.Errorf("ConversationID = %q, want conv-from-meta", req.ConversationID)
		}
	})

	t.Run("resolves job_id from progress", func(t *testing.T) {
		t.Parallel()
		req, _, err := startInput{Prompt: "continue", Resume: "job-with-progress-conv"}.toStartRequest(mgr)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if req.ConversationID != "conv-from-progress" {
			t.Errorf("ConversationID = %q, want conv-from-progress", req.ConversationID)
		}
	})

	t.Run("errors cleanly when job has no conversation_id yet", func(t *testing.T) {
		t.Parallel()
		_, _, err := startInput{Prompt: "continue", Resume: "job-no-conv"}.toStartRequest(mgr)
		if err == nil || !strings.Contains(err.Error(), "job-no-conv") || !strings.Contains(err.Error(), "conversation_id") {
			t.Fatalf("err = %v, want clean error naming job-no-conv and conversation_id", err)
		}
	})

	t.Run("passes raw conversation_id through when no matching job exists", func(t *testing.T) {
		t.Parallel()
		const rawConv = "11111111-2222-3333-4444-555555555555"
		req, _, err := startInput{Prompt: "continue", Resume: rawConv}.toStartRequest(mgr)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if req.ConversationID != rawConv {
			t.Errorf("ConversationID = %q, want %q", req.ConversationID, rawConv)
		}
	})
}

func TestAgyStartOverMCP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake agy/supervisor scripts require POSIX sh")
	}
	const wantConv = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	mgr, stateDir := newSubagentTestManager(t, testutil.FakeAgy{
		Stdout:         "STARTED OK",
		Exit:           0,
		ConversationID: wantConv,
	}, func(c *config.Config) {
		c.SupervisorExe = writeCancellableSupervisor(t, wantConv)
		c.ConversationIDWait = 10 * time.Second
	})
	cs := connect(t, mgr, nil)

	// mac and remote return tool errors over MCP without starting any job.
	for _, host := range []string{"mac", "remote"} {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyStart,
			Arguments: map[string]any{"prompt": "hello", "host": host},
		})
		if err == nil && (res == nil || !res.IsError) {
			t.Fatalf("host=%q succeeded, want tool error", host)
		}
	}

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name: toolAgyStart,
		Arguments: map[string]any{
			"prompt": "build feature",
			"mode":   "workflow",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("agy_start: err=%v res=%+v", err, res)
	}
	sc := structMap(t, res.StructuredContent)
	jobID, _ := sc["job_id"].(string)
	if jobID == "" {
		t.Fatal("empty job_id")
	}
	t.Cleanup(func() {
		waitForSupervisorArmed(t, stateDir, jobID, 5*time.Second)
		stopAndWaitJob(t, mgr, stateDir, jobID)
	})

	if sc["conversation_id"] != wantConv {
		t.Errorf("conversation_id = %v, want %q", sc["conversation_id"], wantConv)
	}
	if sc["state"] != manager.StateRunning {
		t.Errorf("state = %v, want %q", sc["state"], manager.StateRunning)
	}
	if sc["host"] != subagentHostBot {
		t.Errorf("host = %v, want %q", sc["host"], subagentHostBot)
	}
	if sc["mode"] != subagentModeWorkflow {
		t.Errorf("mode = %v, want %q", sc["mode"], subagentModeWorkflow)
	}
}

func TestAgyCheckEventsInboxAndModeMapping(t *testing.T) {
	t.Parallel()
	stateDir := testutil.StateDir(t)
	mgr := manager.New(config.Config{StateDir: stateDir, MaxConcurrency: 4, DefaultTimeout: time.Minute})
	cs := connect(t, mgr, nil)
	zero := 0

	// Stage a completed workflow job with 14 events (including blank lines and
	// one non-JSON line) plus inbox pending files, a claimed subdir, and a .tmp.
	jobDir := stageJob(t, stateDir, jobstore.Meta{
		ID:             "job-check-1",
		Command:        commandRunWorkflow,
		ConversationID: "conv-check-1",
	}, &zero)
	if err := os.WriteFile(jobstore.OutPath(jobDir), []byte("WORKFLOW RESULT"), 0o600); err != nil {
		t.Fatal(err)
	}

	var eventLines []string
	for i := 1; i <= 13; i++ {
		eventLines = append(eventLines, fmt.Sprintf(`{"seq":%d,"kind":"worker_stop"}`, i))
		if i == 5 || i == 11 {
			eventLines = append(eventLines, "   ")
		}
	}
	eventLines = append(eventLines, "not-valid-json-line")
	if err := os.WriteFile(filepath.Join(jobDir, jobstore.EventsFile), []byte(strings.Join(eventLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	inboxDir := filepath.Join(jobDir, jobstore.InboxDir)
	claimedDir := filepath.Join(inboxDir, "claimed")
	if err := os.MkdirAll(claimedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(inboxDir, "100-a.json"),
		filepath.Join(inboxDir, "200-b.json"),
		filepath.Join(inboxDir, "300-c.tmp"),
		filepath.Join(claimedDir, "050-old.json"),
	} {
		if err := os.WriteFile(p, []byte(`{"message":"hi"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      toolAgyCheck,
		Arguments: map[string]any{"job_id": "job-check-1"},
	})
	if err != nil || res.IsError {
		t.Fatalf("agy_check: err=%v res=%+v", err, res)
	}
	sc := structMap(t, res.StructuredContent)
	if sc["host"] != subagentHostBot {
		t.Errorf("host = %v, want bot", sc["host"])
	}
	if sc["mode"] != subagentModeWorkflow {
		t.Errorf("mode = %v, want workflow", sc["mode"])
	}
	if sc["state"] != manager.StateDone {
		t.Errorf("state = %v, want done", sc["state"])
	}
	if sc["result"] != "WORKFLOW RESULT" {
		t.Errorf("result = %v, want WORKFLOW RESULT", sc["result"])
	}
	assertSubagentNumber(t, sc, "pending_steers", json.Number("2"))

	events, ok := sc["events"].([]any)
	if !ok {
		t.Fatalf("events = %T (%v), want []any", sc["events"], sc["events"])
	}
	if len(events) != 10 {
		t.Fatalf("len(events) = %d, want 10", len(events))
	}
	// First of last 10 should be seq 5 (total 14 non-empty: 1..13 + raw line -> last 10 are 5..13 + raw).
	first, _ := events[0].(map[string]any)
	assertSubagentNumber(t, first, "seq", json.Number("5"))
	ninth, _ := events[8].(map[string]any)
	assertSubagentNumber(t, ninth, "seq", json.Number("13"))
	last, _ := events[9].(map[string]any)
	if last["raw"] != "not-valid-json-line" {
		t.Errorf("events[9] = %v, want raw fallback", last)
	}
	if !jobstore.New(stateDir).Collected("job-check-1") {
		t.Error("terminal agy_check did not mark job collected")
	}

	// Missing events.ndjson and missing inbox/ yield empty array and 0 pending_steers,
	// and empty Command maps back to "plain".
	stageJob(t, stateDir, jobstore.Meta{
		ID:      "job-check-plain",
		Command: "",
	}, &zero)
	resPlain, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      toolAgyCheck,
		Arguments: map[string]any{"job_id": "job-check-plain"},
	})
	if err != nil || resPlain.IsError {
		t.Fatalf("agy_check plain: err=%v res=%+v", err, resPlain)
	}
	scPlain := structMap(t, resPlain.StructuredContent)
	if scPlain["mode"] != subagentModePlain {
		t.Errorf("mode = %v, want plain", scPlain["mode"])
	}
	plainEvents, ok := scPlain["events"].([]any)
	if !ok || len(plainEvents) != 0 {
		t.Errorf("events = %v (%T), want empty slice", scPlain["events"], scPlain["events"])
	}
	assertSubagentNumber(t, scPlain, "pending_steers", json.Number("0"))

	// Missing job_id rejected.
	resEmpty, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      toolAgyCheck,
		Arguments: map[string]any{"job_id": ""},
	})
	if err == nil && (resEmpty == nil || !resEmpty.IsError) {
		t.Fatal("empty job_id succeeded, want error")
	}
}

func TestAgyStopValidationAndExecution(t *testing.T) {
	t.Run("validation rejects missing or ambiguous inputs", func(t *testing.T) {
		t.Parallel()
		stateDir := testutil.StateDir(t)
		mgr := manager.New(config.Config{StateDir: stateDir, MaxConcurrency: 4, DefaultTimeout: time.Minute})
		cs := connect(t, mgr, nil)

		for _, args := range []map[string]any{
			{},
			{"job_id": "j1", "all": true},
		} {
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
				Name:      toolAgyStop,
				Arguments: args,
			})
			if err == nil && (res == nil || !res.IsError) {
				t.Errorf("args %v succeeded, want validation error", args)
			}
		}

		// all=true with no running jobs returns empty array, not null.
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyStop,
			Arguments: map[string]any{"all": true},
		})
		if err != nil || res.IsError {
			t.Fatalf("agy_stop all on empty store: err=%v res=%+v", err, res)
		}
		stopped, ok := structMap(t, res.StructuredContent)["stopped"].([]any)
		if !ok || len(stopped) != 0 {
			t.Fatalf("stopped = %v (%T), want empty array", structMap(t, res.StructuredContent)["stopped"], structMap(t, res.StructuredContent)["stopped"])
		}
	})

	t.Run("stops single running job and all running jobs", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("fake agy/supervisor scripts require POSIX sh")
		}
		mgr, stateDir := newSubagentTestManager(t, testutil.FakeAgy{
			Stdout: "SLEEPING",
			Exit:   0,
		}, func(c *config.Config) {
			c.SupervisorExe = writeCancellableSupervisor(t, "conv-stop")
		})
		cs := connect(t, mgr, nil)

		// Single stop.
		jobSingle, err := mgr.StartJob(manager.StartRequest{Prompt: "one"})
		if err != nil {
			t.Fatal(err)
		}
		waitForSupervisorArmed(t, stateDir, jobSingle.ID, 5*time.Second)
		resSingle, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyStop,
			Arguments: map[string]any{"job_id": jobSingle.ID},
		})
		if err != nil || resSingle.IsError {
			t.Fatalf("agy_stop single: err=%v res=%+v", err, resSingle)
		}
		waitForJobExit(t, stateDir, jobSingle.ID, 5*time.Second)
		scSingle := structMap(t, resSingle.StructuredContent)
		stoppedSingle, _ := scSingle["stopped"].([]any)
		if !slices.Equal(stoppedSingle, []any{jobSingle.ID}) {
			t.Errorf("stopped = %v, want [%s]", stoppedSingle, jobSingle.ID)
		}
		if !jobstore.New(stateDir).Dismissed(jobSingle.ID) {
			t.Error("single stop did not mark job dismissed")
		}
		if st, err := mgr.State(jobSingle.ID); err != nil || st != manager.StateCancelled {
			t.Errorf("single job final state = %q (err=%v), want cancelled", st, err)
		}

		// Stage one already-done job and start two running jobs; all=true must
		// stop only the two running jobs.
		zero := 0
		stageJob(t, stateDir, jobstore.Meta{ID: "already-done-job"}, &zero)
		jobA, err := mgr.StartJob(manager.StartRequest{Prompt: "run-a"})
		if err != nil {
			t.Fatal(err)
		}
		jobB, err := mgr.StartJob(manager.StartRequest{Prompt: "run-b"})
		if err != nil {
			t.Fatal(err)
		}
		waitForSupervisorArmed(t, stateDir, jobA.ID, 5*time.Second)
		waitForSupervisorArmed(t, stateDir, jobB.ID, 5*time.Second)

		resAll, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyStop,
			Arguments: map[string]any{"all": true},
		})
		if err != nil || resAll.IsError {
			t.Fatalf("agy_stop all: err=%v res=%+v", err, resAll)
		}
		waitForJobExit(t, stateDir, jobA.ID, 5*time.Second)
		waitForJobExit(t, stateDir, jobB.ID, 5*time.Second)

		scAll := structMap(t, resAll.StructuredContent)
		stoppedAll, _ := scAll["stopped"].([]any)
		gotIDs := make([]string, 0, len(stoppedAll))
		for _, v := range stoppedAll {
			s, _ := v.(string)
			gotIDs = append(gotIDs, s)
		}
		slices.Sort(gotIDs)
		wantIDs := []string{jobA.ID, jobB.ID}
		slices.Sort(wantIDs)
		if !slices.Equal(gotIDs, wantIDs) {
			t.Errorf("stopped = %v, want %v (already-done-job must not be included)", gotIDs, wantIDs)
		}
		for _, id := range wantIDs {
			if st, err := mgr.State(id); err != nil || st != manager.StateCancelled {
				t.Errorf("job %s final state = %q (err=%v), want cancelled", id, st, err)
			}
		}
	})
}

func TestAgyListKinds(t *testing.T) {
	t.Run("invalid kind and negative limit rejected", func(t *testing.T) {
		t.Parallel()
		stateDir := testutil.StateDir(t)
		mgr := manager.New(config.Config{StateDir: stateDir, MaxConcurrency: 4, DefaultTimeout: time.Minute})
		cs := connect(t, mgr, nil)

		for _, args := range []map[string]any{
			{"kind": "unknown"},
			{"kind": "jobs", "limit": -1},
		} {
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
				Name:      toolAgyList,
				Arguments: args,
			})
			if err == nil && (res == nil || !res.IsError) {
				t.Errorf("args %v succeeded, want error", args)
			}
		}
	})

	t.Run("jobs ordered running first then newest first", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("fake agy/supervisor scripts require POSIX sh")
		}
		mgr, stateDir := newSubagentTestManager(t, testutil.FakeAgy{
			Stdout: "OK",
			Exit:   0,
		}, func(c *config.Config) {
			c.SupervisorExe = writeCancellableSupervisor(t, "conv-live")
		})
		cs := connect(t, mgr, nil)
		zero := 0
		now := time.Now().UTC()

		// Stage two done jobs, one newer than the other, and start one running job
		// whose StartedAt we backdate so running-first beats newer-done!
		stageJob(t, stateDir, jobstore.Meta{
			ID:        "done-older",
			Command:   "swarm",
			StartedAt: now.Add(-5 * time.Minute),
		}, &zero)
		stageJob(t, stateDir, jobstore.Meta{
			ID:        "done-newer",
			Command:   commandRunWorkflow,
			StartedAt: now.Add(5 * time.Minute),
		}, &zero)

		liveJob, err := mgr.StartJob(manager.StartRequest{Prompt: "live"})
		if err != nil {
			t.Fatal(err)
		}
		waitForSupervisorArmed(t, stateDir, liveJob.ID, 5*time.Second)
		t.Cleanup(func() { stopAndWaitJob(t, mgr, stateDir, liveJob.ID) })

		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyList,
			Arguments: map[string]any{"kind": "jobs"},
		})
		if err != nil || res.IsError {
			t.Fatalf("agy_list jobs: err=%v res=%+v", err, res)
		}
		sc := structMap(t, res.StructuredContent)
		jobs, ok := sc["jobs"].([]any)
		if !ok || len(jobs) != 3 {
			t.Fatalf("jobs = %v, want 3 entries", sc["jobs"])
		}
		gotOrder := make([]string, 0, len(jobs))
		for _, raw := range jobs {
			m, _ := raw.(map[string]any)
			id, _ := m["job_id"].(string)
			gotOrder = append(gotOrder, id)
		}
		wantOrder := []string{liveJob.ID, "done-newer", "done-older"}
		if !slices.Equal(gotOrder, wantOrder) {
			t.Errorf("job order = %v, want %v (running first, then newest first)", gotOrder, wantOrder)
		}
		// Check mode mapping on done-newer (run-workflow -> workflow).
		second, _ := jobs[1].(map[string]any)
		if second["mode"] != subagentModeWorkflow {
			t.Errorf("done-newer mode = %v, want workflow", second["mode"])
		}

		// Limit caps the result.
		resLim, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyList,
			Arguments: map[string]any{"kind": "jobs", "limit": 2},
		})
		if err != nil || resLim.IsError {
			t.Fatalf("agy_list jobs limit=2: err=%v res=%+v", err, resLim)
		}
		limJobs, _ := structMap(t, resLim.StructuredContent)["jobs"].([]any)
		if len(limJobs) != 2 {
			t.Errorf("limit=2 returned %d jobs, want 2", len(limJobs))
		}
	})

	t.Run("models include quota pool classification", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("fake agy/supervisor scripts require POSIX sh")
		}
		mgr, _ := newSubagentTestManager(t, testutil.FakeAgy{
			Models: []testutil.FakeModel{
				{ID: "gemini-4-neon-high", Label: "Gemini 4 Neon (High)"},
				{ID: "claude-opus-5-5-high", Label: "Claude Opus 5.5 (High)"},
				{ID: "gpt-5-codex", Label: "GPT-5 Codex"},
			},
		}, nil)
		cs := connect(t, mgr, nil)

		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyList,
			Arguments: map[string]any{"kind": "models"},
		})
		if err != nil || res.IsError {
			t.Fatalf("agy_list models: err=%v res=%+v", err, res)
		}
		models, ok := structMap(t, res.StructuredContent)["models"].([]any)
		if !ok || len(models) != 3 {
			t.Fatalf("models = %v, want 3", structMap(t, res.StructuredContent)["models"])
		}
		wantPools := []string{quotaPoolGemini, quotaPoolClaudeGPT, quotaPoolClaudeGPT}
		for i, wantPool := range wantPools {
			m, _ := models[i].(map[string]any)
			if m["pool"] != wantPool {
				t.Errorf("models[%d] (%v) pool = %v, want %q", i, m["id"], m["pool"], wantPool)
			}
		}
	})

	t.Run("agents respect cwd", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("fake agy/supervisor scripts require POSIX sh")
		}
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		mgr, _ := newSubagentTestManager(t, testutil.FakeAgy{
			Agents:        []string{"global-agent"},
			ProjectDir:    dir,
			ProjectAgents: []string{"repo-agent"},
		}, nil)
		cs := connect(t, mgr, nil)

		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyList,
			Arguments: map[string]any{"kind": "agents", "cwd": dir},
		})
		if err != nil || res.IsError {
			t.Fatalf("agy_list agents: err=%v res=%+v", err, res)
		}
		agents, _ := structMap(t, res.StructuredContent)["agents"].([]any)
		if !slices.Equal(agents, []any{"global-agent", "repo-agent"}) {
			t.Errorf("agents = %v, want [global-agent repo-agent]", agents)
		}
	})

	t.Run("sessions return resumable conversations and filter by cwd", func(t *testing.T) {
		t.Parallel()
		wsA, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		wsB, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cachePath := filepath.Join(t.TempDir(), "last_conversations.json")
		raw, err := json.Marshal(map[string]string{
			wsA: "conv-a",
			wsB: "conv-b",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cachePath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		mgr := manager.New(config.Config{
			StateDir:              testutil.StateDir(t),
			MaxConcurrency:        4,
			DefaultTimeout:        time.Minute,
			ConversationCacheFile: cachePath,
		})
		cs := connect(t, mgr, nil)

		resAll, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyList,
			Arguments: map[string]any{"kind": "sessions"},
		})
		if err != nil || resAll.IsError {
			t.Fatalf("agy_list sessions: err=%v res=%+v", err, resAll)
		}
		allSessions, _ := structMap(t, resAll.StructuredContent)["sessions"].([]any)
		if len(allSessions) != 2 {
			t.Fatalf("all sessions = %v, want 2", allSessions)
		}

		resFiltered, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name:      toolAgyList,
			Arguments: map[string]any{"kind": "sessions", "cwd": wsA},
		})
		if err != nil || resFiltered.IsError {
			t.Fatalf("agy_list sessions filtered: err=%v res=%+v", err, resFiltered)
		}
		filtered, _ := structMap(t, resFiltered.StructuredContent)["sessions"].([]any)
		if len(filtered) != 1 {
			t.Fatalf("filtered sessions = %v, want 1", filtered)
		}
		s0, _ := filtered[0].(map[string]any)
		if s0["conversation_id"] != "conv-a" {
			t.Errorf("filtered conversation_id = %v, want conv-a", s0["conversation_id"])
		}
	})
}
