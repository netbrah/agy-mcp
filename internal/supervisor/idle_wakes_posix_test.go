//go:build linux || darwin

package supervisor

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/hookscripts"
	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/notify"
	"github.com/tphakala/agy-mcp/v2/internal/streamjson"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

// stopPayload is one Stop hook stdin payload, shaped like the Stop events
// recorded in real job dirs (conversationId/rootConversationId,
// terminationReason, fullyIdle).
func stopPayload(conv, root, reason string, fullyIdle bool) string {
	b, _ := json.Marshal(map[string]any{
		"conversationId":     conv,
		"rootConversationId": root,
		"terminationReason":  reason,
		"fullyIdle":          fullyIdle,
		"hookEventName":      "Stop",
	})
	return string(b)
}

// runStopHook runs the embedded notify.sh the way agy runs the Stop hook, with
// the job env the supervisor exports (AGYBOT_JOB_DIR, AGY_BOT_HOOK_ENV).
func runStopHook(t *testing.T, script, jobDir, envPath, payload string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", script)
	cmd.Stdin = strings.NewReader(payload)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"AGYBOT_JOB_DIR=" + jobDir,
		"AGY_BOT_HOOK_ENV=" + envPath,
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("notify.sh: %v (%s)", err, out)
	}
	if strings.TrimSpace(string(out)) != "{}" {
		t.Fatalf("notify.sh output = %q, want {}", out)
	}
}

// TestJobWakesOnlyWhenTerminal replays the Stop sequence of a running job
// through the real notify.sh, then lets the supervisor finish the job, and
// asserts the owning bot is woken exactly once, by the terminal done/failed
// post. Stop events stay logged in events.ndjson for check.
func TestJobWakesOnlyWhenTerminal(t *testing.T) {
	for _, bin := range []string{"sh", "jq", "openssl", "curl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not in PATH", bin)
		}
	}
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	t.Setenv(hostEnvVar, "")

	const root = "conv-idle-1"
	paused := stopPayload(root, root, "NO_TOOL_CALL", false)
	cases := []struct {
		name      string
		payloads  []string
		fake      testutil.FakeAgy
		wantEvent string
	}{
		{
			name: "not-idle leader pauses then success",
			payloads: []string{paused, paused, paused, paused, paused, paused,
				stopPayload("worker-1", root, "NO_TOOL_CALL", false),
				stopPayload("worker-2", root, "TERMINAL_CUSTOM_HOOK", true)},
			fake:      testutil.FakeAgy{Stdout: "done", ConversationID: root, Exit: 0},
			wantEvent: notify.EventDone,
		},
		{
			name: "fully idle root stop then success",
			payloads: []string{paused,
				stopPayload(root, root, "NO_TOOL_CALL", true),
				stopPayload(root, root, "NO_TOOL_CALL", true)},
			fake:      testutil.FakeAgy{Stdout: "done", ConversationID: root, Exit: 0},
			wantEvent: notify.EventDone,
		},
		{
			name: "error pauses then failure",
			payloads: []string{
				stopPayload(root, root, "ERROR", false),
				stopPayload(root, root, "ERROR", false)},
			fake: testutil.FakeAgy{
				Status: streamjson.StatusError, ResultError: "quota reached",
				ConversationID: root, Exit: 3,
			},
			wantEvent: notify.EventFailed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies [][]byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, body)
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			envPath := filepath.Join(t.TempDir(), "bot.env")
			if err := os.WriteFile(envPath, []byte("WEBHOOK_URL="+srv.URL+"\nWEBHOOK_SECRET=idle-secret\nBOT=idle-bot\n"), 0o600); err != nil {
				t.Fatalf("write env: %v", err)
			}
			notifyScript := filepath.Join(t.TempDir(), hookscripts.NotifyScriptName)
			if err := os.WriteFile(notifyScript, hookscripts.Notify, 0o700); err != nil {
				t.Fatalf("write notify.sh: %v", err)
			}

			dir := t.TempDir()
			writeMeta(t, dir, jobstore.Meta{
				ID:        "job-idle-1",
				AgyPath:   testutil.WriteFakeAgy(t, tc.fake),
				Args:      []string{"-p", "hi"},
				StartedAt: time.Now(),
				HookEnv:   envPath,
			})

			// While the job runs: every Stop is logged, none wakes the bot.
			for _, p := range tc.payloads {
				runStopHook(t, notifyScript, dir, envPath, p)
			}
			time.Sleep(time.Second)
			mu.Lock()
			during := len(bodies)
			mu.Unlock()
			if during != 0 {
				t.Fatalf("webhook posts while running = %d, want 0", during)
			}
			ev, err := os.ReadFile(filepath.Join(dir, jobstore.EventsFile))
			if err != nil {
				t.Fatalf("read events: %v", err)
			}
			if strings.TrimSpace(string(ev)) == "" {
				t.Fatalf("Stop events were not logged")
			}

			// agy exits: exactly one terminal wake.
			if err := Run(dir); err != nil {
				t.Fatalf("Run: %v", err)
			}
			// A late background post from notify.sh would land within this window.
			time.Sleep(1500 * time.Millisecond)

			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 1 {
				t.Fatalf("webhook posts = %d, want 1: %q", len(bodies), bodies)
			}
			var p struct {
				Event  string `json:"event"`
				Source string `json:"source"`
				JobID  string `json:"job_id"`
			}
			if err := json.Unmarshal(bodies[0], &p); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if p.Event != tc.wantEvent || p.Source != notify.Source || p.JobID != "job-idle-1" {
				t.Fatalf("post = %s, want event %s from %s", bodies[0], tc.wantEvent, notify.Source)
			}
		})
	}
}
