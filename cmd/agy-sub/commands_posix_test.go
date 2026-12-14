//go:build linux || darwin

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/config"
	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

func waitJobExit(t *testing.T, stateDir, jobID string) {
	t.Helper()
	store := jobstore.New(stateDir)
	testutil.WaitFor(t, 10*time.Second, func() bool {
		_, ok := store.ExitCode(jobID)
		return ok
	}, "job "+jobID+" exit_code sentinel")
}

func TestStartAndResumePosix(t *testing.T) {
	stateDir := testutil.StateDir(t)
	workDir := t.TempDir()

	agySpec := testutil.FakeAgy{
		Stdout:         "hello from fake agy",
		ConversationID: "conv-fresh-123",
	}
	agyPath := testutil.WriteFakeAgy(t, agySpec)
	supPath := testutil.WriteFakeSupervisor(t, testutil.FakeSupervisor{
		AgyPath: agyPath,
		Agy:     &agySpec,
	})

	cfg := config.Config{
		AgyPath:            agyPath,
		SupervisorExe:      supPath,
		StateDir:           stateDir,
		DefaultTimeout:     time.Minute,
		MaxConcurrency:     4,
		ConversationIDWait: 2 * time.Second,
	}
	d := testDeps(cfg, nil)

	// 1. Start a fresh job via stdin prompt.
	code, stdout, stderr := runCLI(t, []string{
		"start", "--host", "bot", "--mode", "swarm", "--cwd", workDir, "-",
	}, "run swarm task", d)
	if code != 0 {
		t.Fatalf("start exit = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var first startOutput
	if err := json.Unmarshal([]byte(stdout), &first); err != nil {
		t.Fatalf("unmarshal start output: %v (raw=%q)", err, stdout)
	}
	t.Cleanup(func() { waitJobExit(t, stateDir, first.JobID) })

	if first.JobID == "" || first.State != manager.StateRunning {
		t.Fatalf("unexpected start output: %+v", first)
	}
	if first.ConversationID != "conv-fresh-123" {
		t.Errorf("conversation_id = %q, want conv-fresh-123", first.ConversationID)
	}
	if first.Host != hostBot || first.Mode != modeSwarm {
		t.Errorf("host=%q mode=%q, want bot/swarm", first.Host, first.Mode)
	}

	// Wait for first job to finish before resuming its conversation.
	waitJobExit(t, stateDir, first.JobID)

	// 2. Resume by job_id -> must resolve to first job's conversation_id.
	code, stdout, stderr = runCLI(t, []string{
		"start", "--cwd", workDir, "--resume", first.JobID, "continue work",
	}, "", d)
	if code != 0 {
		t.Fatalf("resume by job_id exit = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var resumed startOutput
	if err := json.Unmarshal([]byte(stdout), &resumed); err != nil {
		t.Fatalf("unmarshal resumed output: %v", err)
	}
	t.Cleanup(func() { waitJobExit(t, stateDir, resumed.JobID) })

	if resumed.ConversationID != "conv-fresh-123" {
		t.Errorf("resumed conversation_id = %q, want conv-fresh-123", resumed.ConversationID)
	}
	waitJobExit(t, stateDir, resumed.JobID)

	// 3. Resume by raw conversation_id passes it through unchanged.
	code, stdout, stderr = runCLI(t, []string{
		"start", "--cwd", workDir, "--resume", "conv-raw-999", "continue raw",
	}, "", d)
	if code != 0 {
		t.Fatalf("resume by raw conv exit = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var rawResumed startOutput
	if err := json.Unmarshal([]byte(stdout), &rawResumed); err != nil {
		t.Fatalf("unmarshal raw resumed output: %v", err)
	}
	t.Cleanup(func() { waitJobExit(t, stateDir, rawResumed.JobID) })

	if rawResumed.ConversationID != "conv-raw-999" {
		t.Errorf("raw resumed conversation_id = %q, want conv-raw-999", rawResumed.ConversationID)
	}
}

func TestStopRunningSingleAndAllPosix(t *testing.T) {
	stateDir := testutil.StateDir(t)
	workDir := t.TempDir()

	// Build real agy-sub binary so supervisor handles SIGTERM cancel cleanly.
	binPath := filepath.Join(t.TempDir(), "agy-sub")
	buildCmd := exec.CommandContext(t.Context(), "go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build agy-sub: %v\n%s", err, out)
	}

	agyPath := testutil.WriteFakeAgy(t, testutil.FakeAgy{
		Stdout: "slow output",
		Sleep:  30 * time.Second,
	})

	cfg := config.Config{
		AgyPath:            agyPath,
		SupervisorExe:      binPath,
		StateDir:           stateDir,
		DefaultTimeout:     time.Minute,
		MaxConcurrency:     4,
		ConversationIDWait: 0,
	}
	d := testDeps(cfg, nil)

	startRunning := func() string {
		t.Helper()
		code, stdout, stderr := runCLI(t, []string{"start", "--cwd", workDir, "sleep"}, "", d)
		if code != 0 {
			t.Fatalf("start exit = %d (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		var out startOutput
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("unmarshal start: %v", err)
		}
		t.Cleanup(func() {
			_, _, _ = runCLI(t, []string{"stop", out.JobID}, "", d)
			waitJobExit(t, stateDir, out.JobID)
		})
		// Wait until supervisor creates out file so its SIGTERM handler is armed.
		dir, _ := jobstore.New(stateDir).Dir(out.JobID)
		testutil.WaitFor(t, 5*time.Second, func() bool {
			_, err := os.Stat(jobstore.OutPath(dir))
			return err == nil
		}, "supervisor armed for "+out.JobID)
		return out.JobID
	}

	// Single stop.
	j1 := startRunning()
	code, stdout, stderr := runCLI(t, []string{"stop", j1}, "", d)
	if code != 0 {
		t.Fatalf("stop single exit = %d (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	waitJobExit(t, stateDir, j1)
	st, err := manager.New(cfg).Status(j1)
	if err != nil {
		t.Fatalf("status(%s): %v", j1, err)
	}
	if st.State != manager.StateCancelled {
		t.Errorf("job %s state = %q, want cancelled", j1, st.State)
	}

	// Running-first check in list jobs alongside the already-cancelled j1.
	j2 := startRunning()
	j3 := startRunning()

	code, stdout, _ = runCLI(t, []string{"list", "jobs"}, "", d)
	if code != 0 {
		t.Fatalf("list jobs exit = %d (stdout=%q)", code, stdout)
	}
	var listed listJobsOutput
	if err := json.Unmarshal([]byte(stdout), &listed); err != nil {
		t.Fatalf("unmarshal list jobs: %v", err)
	}
	if len(listed.Jobs) != 3 {
		t.Fatalf("len(jobs) = %d, want 3", len(listed.Jobs))
	}
	if listed.Jobs[0].State != manager.StateRunning || listed.Jobs[1].State != manager.StateRunning || listed.Jobs[2].JobID != j1 {
		t.Errorf("expected running jobs first and finished j1 last, got %+v", listed.Jobs)
	}

	// Stop --all stops both j2 and j3 (skipping already-cancelled j1).
	code, stdout, stderr = runCLI(t, []string{"stop", "--all"}, "", d)
	if code != 0 {
		t.Fatalf("stop --all exit = %d (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var stoppedAll stopAllOutput
	if err := json.Unmarshal([]byte(stdout), &stoppedAll); err != nil {
		t.Fatalf("unmarshal stop --all: %v", err)
	}
	if stoppedAll.Count != 2 {
		t.Errorf("stop --all count = %d, want 2 (%+v)", stoppedAll.Count, stoppedAll)
	}
	waitJobExit(t, stateDir, j2)
	waitJobExit(t, stateDir, j3)
}

func TestListModelsAgentsAndUsagePosix(t *testing.T) {
	stateDir := testutil.StateDir(t)
	projDir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(projDir); err == nil {
		projDir = resolved
	}

	resetTime := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	agyPath := testutil.WriteFakeAgy(t, testutil.FakeAgy{
		Models: []testutil.FakeModel{
			{ID: "claude-opus-5-5-high", Label: "Claude Opus 5.5 (High)"},
			{ID: "gpt-5.4", Label: "GPT 5.4"},
			{ID: "gemini-4-neon-high", Label: "Gemini 4 Neon (High)"},
		},
		Agents:        []string{"default-agent"},
		ProjectDir:    projDir,
		ProjectAgents: []string{"repo-reviewer"},
		Usage: []testutil.FakeQuotaGroup{
			{
				Name:        "Gemini Models",
				Description: "Shared by Gemini models",
				Buckets: []testutil.FakeQuotaBucket{
					{ID: "5h", Name: "5-hour", Window: "5h", RemainingFraction: 0.75, ResetTime: resetTime},
				},
			},
		},
	})

	cfg := config.Config{
		AgyPath:       agyPath,
		StateDir:      stateDir,
		QuotaLow:      0.25,
		QuotaCritical: 0.05,
	}
	d := testDeps(cfg, nil)

	// 1. list models with pool assignment.
	code, stdout, stderr := runCLI(t, []string{"list", "models"}, "", d)
	if code != 0 {
		t.Fatalf("list models exit = %d (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var modelsOut listModelsOutput
	if err := json.Unmarshal([]byte(stdout), &modelsOut); err != nil {
		t.Fatalf("unmarshal models: %v", err)
	}
	if len(modelsOut.Models) != 3 {
		t.Fatalf("len(models) = %d, want 3", len(modelsOut.Models))
	}
	if modelsOut.Models[0].Pool != poolClaudeGPT || modelsOut.Models[1].Pool != poolClaudeGPT || modelsOut.Models[2].Pool != poolGemini {
		t.Errorf("unexpected pools: %+v", modelsOut.Models)
	}

	// 2. list agents with --cwd after kind.
	code, stdout, stderr = runCLI(t, []string{"list", "agents", "--cwd", projDir}, "", d)
	if code != 0 {
		t.Fatalf("list agents exit = %d (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var agentsOut listAgentsOutput
	if err := json.Unmarshal([]byte(stdout), &agentsOut); err != nil {
		t.Fatalf("unmarshal agents: %v", err)
	}
	if len(agentsOut.Agents) != 2 || agentsOut.Agents[1] != "repo-reviewer" {
		t.Errorf("unexpected agents: %+v", agentsOut.Agents)
	}

	// 3. usage.
	code, stdout, stderr = runCLI(t, []string{"usage"}, "", d)
	if code != 0 {
		t.Fatalf("usage exit = %d (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	var usageOut usageOutput
	if err := json.Unmarshal([]byte(stdout), &usageOut); err != nil {
		t.Fatalf("unmarshal usage: %v", err)
	}
	if len(usageOut.Groups) != 1 || usageOut.Groups[0].Name != "Gemini Models" || usageOut.Groups[0].RemainingPercent != 75 || usageOut.Groups[0].Level != string(manager.QuotaOK) {
		t.Errorf("unexpected usage: %+v", usageOut)
	}
}

func TestBinarySelfContainedSupervisorPosix(t *testing.T) {
	stateDir := testutil.StateDir(t)
	workDir := t.TempDir()

	binPath := filepath.Join(t.TempDir(), "agy-sub")
	buildCmd := exec.CommandContext(t.Context(), "go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build agy-sub: %v\n%s", err, out)
	}

	agyPath := testutil.WriteFakeAgy(t, testutil.FakeAgy{
		Stdout:         "self-contained answer",
		ConversationID: "conv-self-1",
	})

	env := append(os.Environ(),
		config.EnvStateDir+"="+stateDir,
		config.EnvAgyPath+"="+agyPath,
	)

	startCmd := exec.CommandContext(t.Context(), binPath, "start", "--cwd", workDir, "hello self")
	startCmd.Env = env
	outBytes, err := startCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agy-sub start failed: %v\n%s", err, outBytes)
	}
	var started startOutput
	if err := json.Unmarshal(outBytes, &started); err != nil {
		t.Fatalf("unmarshal start output: %v\n%s", err, outBytes)
	}
	waitJobExit(t, stateDir, started.JobID)

	checkCmd := exec.CommandContext(t.Context(), binPath, "check", started.JobID)
	checkCmd.Env = env
	checkBytes, err := checkCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agy-sub check failed: %v\n%s", err, checkBytes)
	}
	var checked checkOutput
	if err := json.Unmarshal(checkBytes, &checked); err != nil {
		t.Fatalf("unmarshal check output: %v\n%s", err, checkBytes)
	}
	if checked.State != manager.StateDone || !strings.Contains(checked.Result, "self-contained answer") {
		t.Errorf("unexpected check output: %+v", checked)
	}
}
