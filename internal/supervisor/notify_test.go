package supervisor

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/notify"
	"github.com/tphakala/agy-mcp/v2/internal/streamjson"
)

func TestMain(m *testing.M) {
	_ = os.Unsetenv("AGY_BOT_HOOK_ENV")
	_ = os.Unsetenv("AGY_BOT")
	_ = os.Unsetenv("AGY_BOT_HOOK_FROM_ENV")
	_ = os.Unsetenv("AGYBOT_JOB_DIR")
	os.Exit(m.Run())
}

func TestResolveHookEnv(t *testing.T) {
	t.Setenv("AGY_BOT_HOOK_ENV", "/tmp/should-be-ignored.env")

	// Under go test, delivery is blocked unless AGYSUB_TEST_ALLOW_NOTIFY=1.
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "")
	if got := resolveHookEnv(jobstore.Meta{HookEnv: "/tmp/job.env"}); got != "" {
		t.Fatalf("resolveHookEnv without test allow = %q, want empty", got)
	}

	// With test allow set, only Meta.HookEnv is used; inherited AGY_BOT_HOOK_ENV is ignored.
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	if got := resolveHookEnv(jobstore.Meta{}); got != "" {
		t.Fatalf("resolveHookEnv with empty Meta.HookEnv = %q, want empty", got)
	}
	if got := resolveHookEnv(jobstore.Meta{HookEnv: " /tmp/job.env "}); got != "/tmp/job.env" {
		t.Fatalf("resolveHookEnv with Meta.HookEnv = %q, want /tmp/job.env", got)
	}
}

func TestBuildDonePayload(t *testing.T) {
	t.Run("success with defaults and 3000 rune truncation", func(t *testing.T) {
		t.Setenv(hostEnvVar, "")
		dir := t.TempDir()
		longResp := strings.Repeat("α", 3500)
		started := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
		m := jobstore.Meta{ID: "job-1", StartedAt: started}
		res := &streamjson.Result{
			ConversationID:  "conv-1",
			Status:          streamjson.StatusSuccess,
			Response:        longResp,
			DurationSeconds: 4.25,
			Usage:           &streamjson.Usage{InputTokens: 12, OutputTokens: 8, TotalTokens: 20},
		}

		got := buildDonePayload(dir, m, "grok", res, 0, started.Add(10*time.Second))
		if got.Source != notify.Source || got.Event != notify.EventDone || got.Bot != "grok" ||
			got.JobID != "job-1" || got.Host != "bot" || got.Mode != "plain" ||
			got.ConversationID != "conv-1" || got.Status != streamjson.StatusSuccess ||
			got.ExitCode != 0 || got.DurationS != 4.25 {
			t.Fatalf("unexpected payload: %+v", got)
		}
		if utf8.RuneCountInString(got.Final) != notify.MaxFinalRunes {
			t.Fatalf("final rune count = %d, want %d", utf8.RuneCountInString(got.Final), notify.MaxFinalRunes)
		}
		if got.Usage == nil || got.Usage.TotalTokens != 20 {
			t.Fatalf("usage = %+v, want total 20", got.Usage)
		}
	})

	t.Run("custom host and command mode", func(t *testing.T) {
		t.Setenv(hostEnvVar, "mac")
		dir := t.TempDir()
		m := jobstore.Meta{ID: "job-2", Command: "swarm"}
		res := &streamjson.Result{Status: streamjson.StatusSuccess}
		got := buildDonePayload(dir, m, "bot-a", res, 0, time.Now())
		if got.Host != "mac" || got.Mode != "swarm" || got.Event != notify.EventDone {
			t.Fatalf("payload = %+v", got)
		}
	})

	t.Run("error status with exit 0 is failed", func(t *testing.T) {
		t.Setenv(hostEnvVar, "")
		dir := t.TempDir()
		res := &streamjson.Result{Status: streamjson.StatusError, Error: "quota wall"}
		got := buildDonePayload(dir, jobstore.Meta{ID: "job-3"}, "grok", res, 0, time.Now())
		if got.Event != notify.EventFailed || got.Status != streamjson.StatusError || got.Final != "quota wall" {
			t.Fatalf("payload = %+v", got)
		}
	})

	t.Run("success status with non-zero exit is failed", func(t *testing.T) {
		t.Setenv(hostEnvVar, "")
		dir := t.TempDir()
		res := &streamjson.Result{Status: streamjson.StatusSuccess, Response: "partial"}
		got := buildDonePayload(dir, jobstore.Meta{ID: "job-4"}, "grok", res, 1, time.Now())
		if got.Event != notify.EventFailed || got.ExitCode != 1 {
			t.Fatalf("payload = %+v", got)
		}
	})

	t.Run("nil result recovers conversation from progress and computes duration", func(t *testing.T) {
		t.Setenv(hostEnvVar, "")
		dir := t.TempDir()
		if err := jobstore.WriteProgressDir(dir, jobstore.Progress{ConversationID: "conv-from-progress"}); err != nil {
			t.Fatalf("WriteProgressDir: %v", err)
		}
		started := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
		m := jobstore.Meta{ID: "job-5", StartedAt: started}
		got := buildDonePayload(dir, m, "grok", nil, jobstore.ExitTimeout, started.Add(15*time.Second))
		if got.Event != notify.EventFailed || got.Status != "TIMEOUT" ||
			got.ConversationID != "conv-from-progress" || got.DurationS != 15 {
			t.Fatalf("payload = %+v", got)
		}
	})

	t.Run("cancel falls back to meta conversation id", func(t *testing.T) {
		t.Setenv(hostEnvVar, "")
		dir := t.TempDir()
		m := jobstore.Meta{ID: "job-6", ConversationID: "conv-from-meta"}
		got := buildDonePayload(dir, m, "grok", nil, jobstore.ExitSIGTERM, time.Now())
		if got.Event != notify.EventFailed || got.Status != "CANCELLED" || got.ConversationID != "conv-from-meta" {
			t.Fatalf("payload = %+v", got)
		}
	})

	t.Run("structured output populates final when response is empty", func(t *testing.T) {
		t.Setenv(hostEnvVar, "")
		dir := t.TempDir()
		res := &streamjson.Result{
			Status:           streamjson.StatusSuccess,
			StructuredOutput: json.RawMessage(`{"answer":"ok"}`),
		}
		got := buildDonePayload(dir, jobstore.Meta{ID: "job-7"}, "grok", res, 0, time.Now())
		if got.Event != notify.EventDone || got.Final != `{"answer":"ok"}` {
			t.Fatalf("payload = %+v, want event=done final={\"answer\":\"ok\"}", got)
		}
	})
}

func TestNotifyDoneSkipsIfAlreadyNotified(t *testing.T) {
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	dir := t.TempDir()
	envPath := filepath.Join(dir, "bot.env")
	if err := os.WriteFile(envPath, []byte("WEBHOOK_URL="+srv.URL+"\nWEBHOOK_SECRET=s\nBOT=b\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, jobstore.NotifiedFile), []byte("already\n"), 0o600); err != nil {
		t.Fatalf("write notified: %v", err)
	}

	var errBuf bytes.Buffer
	notifyDone(dir, jobstore.Meta{ID: "job-dup", HookEnv: envPath}, &streamjson.Result{Status: streamjson.StatusSuccess}, 0, &errBuf)
	if got := hits.Load(); got != 0 {
		t.Fatalf("webhook hits = %d, want 0 when %s already exists", got, jobstore.NotifiedFile)
	}
	if errBuf.Len() != 0 {
		t.Fatalf("unexpected err log: %q", errBuf.String())
	}
}

func TestNotifyDoneFailureLogsAndOmitsSentinel(t *testing.T) {
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	const secret = "top-secret-key"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	dir := t.TempDir()
	envPath := filepath.Join(dir, "bot.env")
	if err := os.WriteFile(envPath, []byte("WEBHOOK_URL="+srv.URL+"\nWEBHOOK_SECRET="+secret+"\nBOT=b\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	var errBuf bytes.Buffer
	notifyDone(dir, jobstore.Meta{ID: "job-fail", HookEnv: envPath}, &streamjson.Result{Status: streamjson.StatusSuccess}, 0, &errBuf)
	if !strings.Contains(errBuf.String(), "done webhook failed") {
		t.Fatalf("err log = %q, want done webhook failed note", errBuf.String())
	}
	if strings.Contains(errBuf.String(), secret) {
		t.Fatalf("err log leaked secret: %q", errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(dir, jobstore.NotifiedFile)); !os.IsNotExist(err) {
		t.Fatalf("%s should not exist after failed post (err=%v)", jobstore.NotifiedFile, err)
	}

	// Missing env file also logs without panicking or writing the sentinel.
	errBuf.Reset()
	notifyDone(dir, jobstore.Meta{ID: "job-missing", HookEnv: filepath.Join(dir, "missing.env")}, nil, 1, &errBuf)
	if !strings.Contains(errBuf.String(), "could not load hook env") {
		t.Fatalf("err log = %q, want load hook env error", errBuf.String())
	}
}

func TestNotifyDonePostsFromProcessEnv(t *testing.T) {
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	t.Setenv(notify.EnvHookFromProcess, "1")
	t.Setenv("WEBHOOK_SECRET", "s")
	t.Setenv("BOT", "from-env")

	gotBody := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody <- b
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("WEBHOOK_URL", srv.URL)

	dir := t.TempDir()
	var errBuf bytes.Buffer
	notifyDone(dir, jobstore.Meta{ID: "job-env", Command: "boost"}, &streamjson.Result{Status: streamjson.StatusSuccess}, 0, &errBuf)
	if errBuf.Len() != 0 {
		t.Fatalf("err log = %q", errBuf.String())
	}
	var body []byte
	select {
	case body = <-gotBody:
	default:
		t.Fatal("webhook was not posted")
	}
	var got notify.DonePayload
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body %q: %v", body, err)
	}
	if got.Bot != "from-env" || got.JobID != "job-env" || got.Event != notify.EventDone {
		t.Fatalf("payload = %+v", got)
	}
}

func TestNotifyDoneIgnoresAmbientWebhookWithoutMarker(t *testing.T) {
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	t.Setenv(notify.EnvHookFromProcess, "")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("WEBHOOK_URL", srv.URL)
	t.Setenv("WEBHOOK_SECRET", "s")
	t.Setenv("BOT", "ambient")

	dir := t.TempDir()
	notifyDone(dir, jobstore.Meta{ID: "job-ambient"}, &streamjson.Result{Status: streamjson.StatusSuccess}, 0, &bytes.Buffer{})
	if got := hits.Load(); got != 0 {
		t.Fatalf("webhook hits = %d, want 0 without %s", got, notify.EnvHookFromProcess)
	}
}
