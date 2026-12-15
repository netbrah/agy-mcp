package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/config"
	"github.com/tphakala/agy-mcp/v2/internal/hookscripts"
	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
	"github.com/tphakala/agy-mcp/v2/internal/streamjson"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

func TestMain(m *testing.M) {
	// Never inherit real webhook/job env vars from the developer or bot host.
	_ = os.Unsetenv("AGY_BOT_HOOK_ENV")
	_ = os.Unsetenv("AGY_BOT")
	_ = os.Unsetenv("AGY_BOT_HOOK_FROM_ENV")
	_ = os.Unsetenv("AGYBOT_JOB_DIR")
	os.Exit(m.Run())
}

func testDeps(cfg config.Config, env map[string]string) deps {
	return deps{
		resolveConfig: func() (config.Config, error) { return cfg, nil },
		newManager:    manager.New,
		localHost:     func() string { return hostBot },
		getenv: func(k string) string {
			if env == nil {
				return ""
			}
			return env[k]
		},
	}
}

func runCLI(t *testing.T, args []string, stdin string, d deps) (code int, stdout, stderr string) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	code = run(t.Context(), args, strings.NewReader(stdin), &outBuf, &errBuf, d)
	return code, outBuf.String(), errBuf.String()
}

func decodeErrorJSON(t *testing.T, raw string) string {
	t.Helper()
	var e errorOutput
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		t.Fatalf("expected valid JSON error object, got %q: %v", raw, err)
	}
	if e.Error == "" {
		t.Fatalf("expected non-empty error field in %q", raw)
	}
	return e.Error
}

func stageFinishedJob(t *testing.T, store *jobstore.Store, meta jobstore.Meta, response string) string {
	t.Helper()
	dir, err := store.Create(meta)
	if err != nil {
		t.Fatalf("store.Create(%s): %v", meta.ID, err)
	}
	resBytes, err := json.Marshal(streamjson.Result{
		Status:         streamjson.StatusSuccess,
		Response:       response,
		ConversationID: meta.ConversationID,
		NumTurns:       2,
	})
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if err := jobstore.WriteResultDir(dir, resBytes); err != nil {
		t.Fatalf("WriteResultDir: %v", err)
	}
	if err := jobstore.WriteExitCodeDir(dir, 0); err != nil {
		t.Fatalf("WriteExitCodeDir: %v", err)
	}
	return dir
}

func TestCLIErrorFormatting(t *testing.T) {
	cfg := config.Config{StateDir: testutil.StateDir(t)}
	d := testDeps(cfg, nil)

	cases := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{name: "no args", args: nil, wantSub: "missing subcommand"},
		{name: "unknown subcommand", args: []string{"bogus"}, wantSub: "unknown subcommand"},
		{name: "bad start flag", args: []string{"start", "--no-such-flag", "hi"}, wantSub: "flag provided but not defined"},
		{name: "check missing arg", args: []string{"check"}, wantSub: "usage:"},
		{name: "stop missing arg", args: []string{"stop"}, wantSub: "usage:"},
		{name: "stop both job and all", args: []string{"stop", "--all", "job-1"}, wantSub: "both"},
		{name: "list unknown kind", args: []string{"list", "widgets"}, wantSub: "invalid list kind"},
		{name: "steer missing args", args: []string{"steer", "job-1"}, wantSub: "usage:"},
		{name: "usage bad max-age", args: []string{"usage", "--max-age", "0s"}, wantSub: "invalid max-age"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, tc.args, "", d)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
			}
			msg := decodeErrorJSON(t, stdout)
			if !strings.Contains(msg, tc.wantSub) {
				t.Errorf("error = %q, want substring %q", msg, tc.wantSub)
			}
		})
	}
}

func TestRunJobUsageError(t *testing.T) {
	cfg := config.Config{StateDir: testutil.StateDir(t)}
	code, stdout, stderr := runCLI(t, []string{"run-job"}, "", testDeps(cfg, nil))
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "usage: agy-sub run-job <jobDir>") {
		t.Errorf("stderr = %q, want run-job usage", stderr)
	}
}

func TestParseStartArgs(t *testing.T) {
	env := map[string]string{envHookEnv: "/tmp/bot.env"}
	getenv := func(k string) string { return env[k] }

	t.Run("defaults", func(t *testing.T) {
		p, err := parseStartArgs([]string{"fix the bug"}, strings.NewReader(""), getenv)
		if err != nil {
			t.Fatalf("parseStartArgs: %v", err)
		}
		if p.host != hostBot {
			t.Errorf("host = %q, want %q", p.host, hostBot)
		}
		if p.mode != modePlain || p.req.Command != "" {
			t.Errorf("mode=%q command=%q, want plain / empty", p.mode, p.req.Command)
		}
		if p.req.SkipInterview {
			t.Errorf("SkipInterview = true, want false for plain")
		}
		if !p.req.DisableMemory {
			t.Errorf("DisableMemory = false, want true by default")
		}
		if p.req.HookEnv != "/tmp/bot.env" {
			t.Errorf("HookEnv = %q, want /tmp/bot.env", p.req.HookEnv)
		}
		if p.req.Prompt != "fix the bug" {
			t.Errorf("Prompt = %q", p.req.Prompt)
		}
	})

	t.Run("mode mapping and skip-interview defaults", func(t *testing.T) {
		cases := []struct {
			args          []string
			wantMode      string
			wantCommand   string
			wantSkipInter bool
		}{
			{args: []string{"--mode", "plain", "p"}, wantMode: "plain", wantCommand: "", wantSkipInter: false},
			{args: []string{"--mode", "boost", "p"}, wantMode: "boost", wantCommand: "boost", wantSkipInter: false},
			{args: []string{"--mode", "swarm", "p"}, wantMode: "swarm", wantCommand: "swarm", wantSkipInter: false},
			{args: []string{"--mode", "goal", "p"}, wantMode: "goal", wantCommand: "goal", wantSkipInter: false},
			{args: []string{"--mode", "workflow", "p"}, wantMode: "workflow", wantCommand: "run-workflow", wantSkipInter: false},
			{args: []string{"--mode", "teamwork", "p"}, wantMode: "teamwork", wantCommand: "teamwork", wantSkipInter: true},
			{args: []string{"--mode", "teamwork", "--skip-interview=false", "p"}, wantMode: "teamwork", wantCommand: "teamwork", wantSkipInter: false},
			{args: []string{"--mode", "teamwork", "--skip-interview=true", "p"}, wantMode: "teamwork", wantCommand: "teamwork", wantSkipInter: true},
			{args: []string{"--mode", "plain", "--skip-interview=true", "p"}, wantMode: "plain", wantCommand: "", wantSkipInter: true},
		}
		for _, tc := range cases {
			p, err := parseStartArgs(tc.args, strings.NewReader(""), getenv)
			if err != nil {
				t.Fatalf("args %v: %v", tc.args, err)
			}
			if p.mode != tc.wantMode || p.req.Command != tc.wantCommand || p.req.SkipInterview != tc.wantSkipInter {
				t.Errorf("args %v: got mode=%q cmd=%q skip=%v, want mode=%q cmd=%q skip=%v",
					tc.args, p.mode, p.req.Command, p.req.SkipInterview, tc.wantMode, tc.wantCommand, tc.wantSkipInter)
			}
		}
	})

	t.Run("stdin prompt and flags", func(t *testing.T) {
		args := []string{
			"--host", "mac",
			"--mode", "swarm",
			"--cwd", "/tmp/work",
			"--model", "gemini-4-neon-high",
			"--effort", "xhigh",
			"--hook-env", "/custom/mac.env",
			"--resume", "job-abc",
			"--timeout", "2h",
			"--json-schema", `{"type":"object"}`,
			"--priority", "optional",
			"--agent", "reviewer",
			"--sandbox",
			"--isolated",
			"--disable-memory=false",
			"-",
		}
		p, err := parseStartArgs(args, strings.NewReader("prompt from stdin"), getenv)
		if err != nil {
			t.Fatalf("parseStartArgs: %v", err)
		}
		if p.host != hostMac {
			t.Errorf("host = %q, want mac", p.host)
		}
		if p.req.Prompt != "prompt from stdin" {
			t.Errorf("Prompt = %q", p.req.Prompt)
		}
		if p.req.Cwd != "/tmp/work" || p.req.Model != "gemini-4-neon-high" || p.req.Effort != "xhigh" {
			t.Errorf("unexpected req fields: %+v", p.req)
		}
		if p.req.HookEnv != "/custom/mac.env" || p.resume != "job-abc" || p.req.Timeout != 2*time.Hour {
			t.Errorf("unexpected hook/resume/timeout: %+v resume=%q", p.req, p.resume)
		}
		if p.req.JSONSchema != `{"type":"object"}` || p.req.Priority != manager.PriorityOptional || p.req.Agent != "reviewer" {
			t.Errorf("unexpected schema/priority/agent: %+v", p.req)
		}
		if !p.req.Sandbox || !p.req.Isolated || p.req.DisableMemory {
			t.Errorf("unexpected booleans: sandbox=%v isolated=%v disableMemory=%v", p.req.Sandbox, p.req.Isolated, p.req.DisableMemory)
		}
	})

	t.Run("timeout seconds", func(t *testing.T) {
		p, err := parseStartArgs([]string{"--timeout", "90", "hello"}, strings.NewReader(""), getenv)
		if err != nil {
			t.Fatalf("parseStartArgs: %v", err)
		}
		if p.req.Timeout != 90*time.Second {
			t.Errorf("Timeout = %v, want 90s", p.req.Timeout)
		}
	})

	t.Run("errors", func(t *testing.T) {
		errCases := []struct {
			name    string
			args    []string
			stdin   string
			wantSub string
		}{
			{name: "remote host", args: []string{"--host", "remote", "p"}, wantSub: "not implemented"},
			{name: "unknown host", args: []string{"--host", "mars", "p"}, wantSub: "invalid host"},
			{name: "unknown mode", args: []string{"--mode", "turbo", "p"}, wantSub: "invalid mode"},
			{name: "invalid effort", args: []string{"--effort", "ultra", "p"}, wantSub: "invalid effort"},
			{name: "invalid priority", args: []string{"--priority", "urgent", "p"}, wantSub: "invalid priority"},
			{name: "negative timeout", args: []string{"--timeout", "-5s", "p"}, wantSub: "positive"},
			{name: "over max timeout", args: []string{"--timeout", "48h", "p"}, wantSub: "exceeds maximum"},
			{name: "missing prompt", args: []string{"--mode", "plain"}, wantSub: "missing prompt"},
			{name: "empty stdin prompt", args: []string{"-"}, stdin: "   \n", wantSub: "must not be empty"},
			{name: "extra trailing arg", args: []string{"first", "--model", "x"}, wantSub: "unexpected extra argument"},
		}
		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := parseStartArgs(tc.args, strings.NewReader(tc.stdin), getenv)
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantSub)
				}
				if !strings.Contains(err.Error(), tc.wantSub) {
					t.Errorf("error = %q, want substring %q", err.Error(), tc.wantSub)
				}
			})
		}
	})
}

func TestCheckEventsAndInbox(t *testing.T) {
	stateDir := testutil.StateDir(t)
	store := jobstore.New(stateDir)
	jobID := "1700000000000-checktest"
	dir := stageFinishedJob(t, store, jobstore.Meta{
		ID:             jobID,
		Command:        "run-workflow",
		ConversationID: "conv-wf-1",
		Model:          "gemini-4-neon-high",
		StartedAt:      time.Now().Add(-5 * time.Second).UTC(),
	}, "all steps finished")

	// Write 15 events (plus a non-JSON line) so we verify tail-10 behavior.
	var evBuf strings.Builder
	for i := 1; i <= 14; i++ {
		fmt.Fprintf(&evBuf, `{"seq":%d,"kind":"worker_stop"}`+"\n", i)
	}
	evBuf.WriteString("plain text fallback line\n")
	if err := os.WriteFile(filepath.Join(dir, jobstore.EventsFile), []byte(evBuf.String()), 0o600); err != nil {
		t.Fatalf("write events: %v", err)
	}

	// Stage pending steers in inbox/ plus a claimed/ subdir and non-json file that must be ignored.
	inboxPath := filepath.Join(dir, jobstore.InboxDir)
	if err := os.MkdirAll(filepath.Join(inboxPath, "claimed"), 0o700); err != nil {
		t.Fatalf("mkdir inbox/claimed: %v", err)
	}
	for _, f := range []string{"1-a.json", "2-b.json", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(inboxPath, f), []byte(`{"message":"hi"}`), 0o600); err != nil {
			t.Fatalf("write inbox %s: %v", f, err)
		}
	}
	if err := os.WriteFile(filepath.Join(inboxPath, "claimed", "0-done.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write claimed: %v", err)
	}

	cfg := config.Config{StateDir: stateDir}
	code, stdout, stderr := runCLI(t, []string{"check", jobID}, "", testDeps(cfg, nil))
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	var out checkOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("unmarshal check output: %v (raw=%q)", err, stdout)
	}
	if out.JobID != jobID || out.State != manager.StateDone {
		t.Errorf("job_id=%q state=%q, want %q / done", out.JobID, out.State, jobID)
	}
	if out.Mode != modeWorkflow {
		t.Errorf("mode = %q, want %q", out.Mode, modeWorkflow)
	}
	if out.Host != hostBot {
		t.Errorf("host = %q, want %q", out.Host, hostBot)
	}
	if out.ConversationID != "conv-wf-1" || out.Result != "all steps finished" {
		t.Errorf("conv=%q result=%q", out.ConversationID, out.Result)
	}
	if out.PendingSteers != 2 {
		t.Errorf("pending_steers = %d, want 2", out.PendingSteers)
	}
	if len(out.Events) != 10 {
		t.Fatalf("len(events) = %d, want 10", len(out.Events))
	}
	// First kept event should be seq 6 (events 1..5 dropped), last should be the plain fallback string.
	var firstEv struct {
		Seq int `json:"seq"`
	}
	if err := json.Unmarshal(out.Events[0], &firstEv); err != nil || firstEv.Seq != 6 {
		t.Errorf("events[0] = %s, want seq=6 (err=%v)", out.Events[0], err)
	}
	var lastEv string
	if err := json.Unmarshal(out.Events[9], &lastEv); err != nil || lastEv != "plain text fallback line" {
		t.Errorf("events[9] = %s, want plain text string (err=%v)", out.Events[9], err)
	}
}

func TestSteerErrorPropagationAndFlagOrder(t *testing.T) {
	stateDir := testutil.StateDir(t)
	cfg := config.Config{StateDir: stateDir}
	d := testDeps(cfg, nil)

	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{name: "target after job", args: []string{"steer", "job-1", "--target", "conv-9", "change plan"}},
		{name: "target before job", args: []string{"steer", "--target", "conv-9", "job-1", "change plan"}},
		{name: "message from stdin", args: []string{"steer", "job-1", "-"}, stdin: "message from stdin"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, _ := runCLI(t, tc.args, tc.stdin, d)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1 (stdout=%q)", code, stdout)
			}
			msg := decodeErrorJSON(t, stdout)
			// Steer is implemented now: an unknown job must surface the manager's
			// error (naming the job), proving args parsed in every flag order.
			if !strings.Contains(msg, "job-1") {
				t.Errorf("error = %q, want the manager's unknown-job error", msg)
			}
		})
	}
}

func TestStopFinishedAndEmptyAll(t *testing.T) {
	stateDir := testutil.StateDir(t)
	store := jobstore.New(stateDir)
	jobID := "1700000000001-finished"
	stageFinishedJob(t, store, jobstore.Meta{
		ID:        jobID,
		StartedAt: time.Now().Add(-10 * time.Second).UTC(),
	}, "done")

	cfg := config.Config{StateDir: stateDir}
	d := testDeps(cfg, nil)

	// Single stop on a finished job succeeds as a no-op and marks dismissed.
	code, stdout, _ := runCLI(t, []string{"stop", jobID}, "", d)
	if code != 0 {
		t.Fatalf("stop single exit = %d, want 0 (stdout=%q)", code, stdout)
	}
	var one stopOneOutput
	if err := json.Unmarshal([]byte(stdout), &one); err != nil {
		t.Fatalf("unmarshal stop single: %v", err)
	}
	if one.JobID != jobID || one.State != manager.StateDone {
		t.Errorf("got %+v, want job_id=%q state=done", one, jobID)
	}
	if !store.Dismissed(jobID) {
		t.Errorf("expected job %s to be marked dismissed", jobID)
	}

	// stop --all skips finished jobs and returns count 0 with empty array.
	code, stdout, _ = runCLI(t, []string{"stop", "--all"}, "", d)
	if code != 0 {
		t.Fatalf("stop --all exit = %d, want 0 (stdout=%q)", code, stdout)
	}
	var all stopAllOutput
	if err := json.Unmarshal([]byte(stdout), &all); err != nil {
		t.Fatalf("unmarshal stop --all: %v", err)
	}
	if all.Count != 0 || all.Stopped == nil || len(all.Stopped) != 0 {
		t.Errorf("got %+v, want empty non-nil stopped slice with count 0", all)
	}
}

func TestModelPoolAssignment(t *testing.T) {
	cases := []struct {
		id   string
		want string
	}{
		{"claude-opus-5-5-high", poolClaudeGPT},
		{"claude-sonnet-5-5-medium", poolClaudeGPT},
		{"gpt-5.4", poolClaudeGPT},
		{"CLAUDE-3-7", poolClaudeGPT},
		{"gemini-4-neon-high", poolGemini},
		{"gemini-4-hydrogen", poolGemini},
		{"other-model", poolGemini},
	}
	for _, tc := range cases {
		if got := modelPool(tc.id); got != tc.want {
			t.Errorf("modelPool(%q) = %q, want %q", tc.id, got, tc.want)
		}
	}
}

func TestListJobsSortingAndDefaultKind(t *testing.T) {
	stateDir := testutil.StateDir(t)
	store := jobstore.New(stateDir)

	now := time.Now().UTC()
	stageFinishedJob(t, store, jobstore.Meta{
		ID:        "job-old",
		Command:   "",
		StartedAt: now.Add(-2 * time.Minute),
	}, "old")
	stageFinishedJob(t, store, jobstore.Meta{
		ID:        "job-new",
		Command:   "swarm",
		StartedAt: now.Add(-1 * time.Minute),
	}, "new")

	cfg := config.Config{StateDir: stateDir}
	d := testDeps(cfg, nil)

	// Default kind (no arg) returns jobs sorted newest first.
	code, stdout, stderr := runCLI(t, []string{"list"}, "", d)
	if code != 0 {
		t.Fatalf("list exit = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var out listJobsOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("unmarshal list jobs: %v", err)
	}
	if len(out.Jobs) != 2 {
		t.Fatalf("len(jobs) = %d, want 2", len(out.Jobs))
	}
	if out.Jobs[0].JobID != "job-new" || out.Jobs[0].Mode != modeSwarm {
		t.Errorf("jobs[0] = %+v, want job-new / swarm", out.Jobs[0])
	}
	if out.Jobs[1].JobID != "job-old" || out.Jobs[1].Mode != modePlain {
		t.Errorf("jobs[1] = %+v, want job-old / plain", out.Jobs[1])
	}
}

func TestListSessions(t *testing.T) {
	stateDir := testutil.StateDir(t)
	cacheDir := t.TempDir()
	wsA := filepath.Join(cacheDir, "repo-a")
	wsB := filepath.Join(cacheDir, "repo-b")
	if err := os.MkdirAll(wsA, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wsB, 0o700); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(wsA); err == nil {
		wsA = resolved
	}
	if resolved, err := filepath.EvalSymlinks(wsB); err == nil {
		wsB = resolved
	}
	cacheFile := filepath.Join(cacheDir, "last_conversations.json")
	payload, _ := json.Marshal(map[string]string{
		wsA: "conv-a",
		wsB: "conv-b",
	})
	if err := os.WriteFile(cacheFile, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		StateDir:              stateDir,
		ConversationCacheFile: cacheFile,
	}
	d := testDeps(cfg, nil)

	code, stdout, _ := runCLI(t, []string{"list", "sessions", "--cwd", wsA}, "", d)
	if code != 0 {
		t.Fatalf("list sessions exit = %d, want 0 (stdout=%q)", code, stdout)
	}
	var out listSessionsOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("unmarshal list sessions: %v", err)
	}
	if len(out.Sessions) != 1 || out.Sessions[0].ConversationID != "conv-a" {
		t.Errorf("sessions = %+v, want only conv-a", out.Sessions)
	}
}

func TestInstallHooksDryRunAndBot(t *testing.T) {
	tmp := t.TempDir()
	hooksFile := filepath.Join(tmp, "config", "hooks.json")
	hookDir := filepath.Join(tmp, "agy-bot-hook")

	// Seed an existing hooks.json with an unrelated entry to verify preservation.
	if err := os.MkdirAll(filepath.Dir(hooksFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksFile, []byte(`{"other-hook":{"Stop":[{"type":"command","command":"/bin/true","timeout":5}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	d := testDeps(config.Config{StateDir: testutil.StateDir(t)}, nil)

	// 1. Dry-run prints merged hooks JSON directly without writing scripts or env.
	code, stdout, stderr := runCLI(t, []string{
		"install-hooks", "--hooks-file", hooksFile, "--dir", hookDir, "--bot", "alice", "--dry-run",
	}, "", d)
	if code != 0 {
		t.Fatalf("dry-run exit = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var merged map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &merged); err != nil {
		t.Fatalf("dry-run stdout is not valid JSON: %v (raw=%q)", err, stdout)
	}
	for _, key := range []string{"other-hook", hookscripts.NotifyHookKey, hookscripts.SteerHookKey} {
		if _, ok := merged[key]; !ok {
			t.Errorf("merged hooks missing key %q", key)
		}
	}
	if _, err := os.Stat(hookDir); !os.IsNotExist(err) {
		t.Errorf("dry-run should not create %s", hookDir)
	}

	// 2. Real install writes scripts, merges hooks.json, creates backup and bot env file.
	code, stdout, stderr = runCLI(t, []string{
		"install-hooks", "--hooks-file", hooksFile, "--dir", hookDir, "--bot", "alice",
	}, "", d)
	if code != 0 {
		t.Fatalf("install exit = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var res hookscripts.InstallResult
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("unmarshal install result: %v (raw=%q)", err, stdout)
	}
	if !res.EnvCreated || res.EnvFile != filepath.Join(hookDir, "alice.env") {
		t.Errorf("unexpected env result: %+v", res)
	}
	if res.BackupFile == "" {
		t.Errorf("expected backup file to be created")
	}

	// Put a secret into alice.env and re-run install-hooks: secret must stay intact and never appear on stdout.
	secret := "super-secret-webhook-token-12345"
	if err := os.WriteFile(res.EnvFile, []byte("WEBHOOK_URL=https://example.invalid\nWEBHOOK_SECRET="+secret+"\nBOT=alice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ = runCLI(t, []string{
		"install-hooks", "--hooks-file", hooksFile, "--dir", hookDir, "--bot", "alice",
	}, "", d)
	if code != 0 {
		t.Fatalf("second install exit = %d, want 0 (stdout=%q)", code, stdout)
	}
	if strings.Contains(stdout, secret) {
		t.Fatalf("install-hooks leaked secret to stdout")
	}
	envBytes, err := os.ReadFile(res.EnvFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(envBytes), secret) {
		t.Errorf("existing bot env file was overwritten")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(res.EnvFile)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("env file mode = %o, want 0600", info.Mode().Perm())
		}
	}
}

func TestResolveSubConfigPinsSupervisorExe(t *testing.T) {
	t.Setenv(config.EnvStateDir, testutil.StateDir(t))
	// Clear AGY_MCP_AGY_PATH so Resolve does not fail on a bad override in the host env.
	t.Setenv(config.EnvAgyPath, "")

	cfg, err := resolveSubConfig()
	if err != nil {
		t.Fatalf("resolveSubConfig: %v", err)
	}
	wantExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	if cfg.SupervisorExe != wantExe {
		t.Errorf("SupervisorExe = %q, want %q", cfg.SupervisorExe, wantExe)
	}
}

// TestStartRejectsMissingCwd: agy-sub start with a cwd that does not
// exist fails before spawning, with an error naming the path (agy-sub has no --add-dir flag; dirs reach the
// manager only through agy_run). The configured agy
// path is a binary that does not exist, so reaching a spawn would fail
// differently; no model runs.
func TestStartRejectsMissingCwd(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	cfg := config.Config{StateDir: testutil.StateDir(t), AgyPath: filepath.Join(t.TempDir(), "agy-never-run")}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"cwd", []string{"start", "--cwd", missing, "hi"}, "cwd does not exist: " + missing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, tc.args, "", testDeps(cfg, nil))
			if code != 1 {
				t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
			}
			if msg := decodeErrorJSON(t, stdout); !strings.Contains(msg, tc.want) {
				t.Errorf("error = %q, want it to contain %q", msg, tc.want)
			}
		})
	}
}
