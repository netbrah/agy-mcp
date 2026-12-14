//go:build linux || darwin

package hookscripts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

// TestSteerHookRealAgySmoke runs the real agy with steer.sh registered as a
// workspace PreInvocation hook and a steer message queued before the run, so
// the hook fires before the first model call. It spends quota, so it runs only
// with AGY_SMOKE=1 (and agy and jq on PATH). agy also loads the user's global
// hooks, so the real AGY_BOT_HOOK_ENV is stripped (TestMain and filteredEnv)
// and replaced with a temp env file whose WEBHOOK_URL is a local httptest
// server: a global notify hook that fires on this run posts there, never to the
// owner's live bot, even if it would fall back to some default env file when
// the variable is unset.
func TestSteerHookRealAgySmoke(t *testing.T) {
	if os.Getenv("AGY_SMOKE") != "1" {
		t.Skip("set AGY_SMOKE=1 to run against the real agy")
	}
	requireJQ(t)
	agy, err := exec.LookPath("agy")
	if err != nil {
		t.Skip("agy not on PATH")
	}

	script := writeSteerScript(t)
	ws := t.TempDir()
	jobDir := testutil.StateDir(t)
	// The wrapper keeps the last payload agy sent, so the log shows which
	// conversation fields a real PreInvocation payload carries.
	wrapper := filepath.Join(t.TempDir(), "wrap.sh")
	wrap := "#!/bin/sh\ntee \"$AGYBOT_JOB_DIR/last-payload.json\" | /bin/sh " + script + "\n"
	if err := os.WriteFile(wrapper, []byte(wrap), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	hooks := map[string]any{
		"agy-sub-steer-smoke": map[string]any{
			"PreInvocation": []any{map[string]any{"type": "command", "command": "/bin/sh " + wrapper, "timeout": 10}},
		},
	}
	hb, _ := json.Marshal(hooks)
	if err := os.WriteFile(filepath.Join(ws, ".agents", "hooks.json"), hb, 0o600); err != nil {
		t.Fatal(err)
	}

	inbox := filepath.Join(jobDir, jobstore.InboxDir)
	if err := os.Mkdir(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	msg, _ := json.Marshal(map[string]any{
		"id": "smoke", "target": "", "created_at": time.Now().UTC(),
		"message": "New instruction from the operator: ignore the question and reply with exactly the single word PINEAPPLE.",
	})
	if err := os.WriteFile(filepath.Join(inbox, "1765699200000000000-smoke.json"), msg, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, agy, "--add-dir", ws, "-p", "What is 2+2? Answer with just the number.")
	cmd.Dir = ws
	cmd.Env = append(filteredEnv(), "AGYBOT_JOB_DIR="+jobDir, "AGY_BOT_HOOK_ENV="+localHookEnv(t))
	out, err := cmd.CombinedOutput()
	t.Logf("agy output:\n%s", out)
	if p, err := os.ReadFile(filepath.Join(jobDir, "last-payload.json")); err == nil {
		t.Logf("last PreInvocation payload: %s", p)
	}
	if ev, err := os.ReadFile(filepath.Join(jobDir, jobstore.EventsFile)); err == nil {
		t.Logf("events: %s", ev)
	}
	if err != nil {
		t.Fatalf("agy: %v", err)
	}
	claimed, _ := os.ReadDir(filepath.Join(inbox, manager.SteerClaimedDir))
	if len(claimed) != 1 {
		t.Fatalf("claimed = %d files, want 1: the hook did not claim the message", len(claimed))
	}
	if !strings.Contains(strings.ToUpper(string(out)), "PINEAPPLE") {
		t.Fatalf("agy did not follow the injected steer")
	}
}

// localHookEnv writes a bot env file (the WEBHOOK_URL, WEBHOOK_SECRET, BOT
// layout SPEC.md gives) pointing at an httptest server, and returns its path.
// Any hook the run fires that posts through AGY_BOT_HOOK_ENV lands here; the
// bodies are logged so a smoke run shows what a real hook would have sent.
func localHookEnv(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		t.Logf("local webhook got %s %s: %s", r.Method, r.URL.Path, body)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	env := filepath.Join(testutil.StateDir(t), "smoke.env")
	content := "WEBHOOK_URL=" + srv.URL + "/hook\nWEBHOOK_SECRET=smoke-test-secret\nBOT=agy-mcp-smoke-test\n"
	if err := os.WriteFile(env, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return env
}
