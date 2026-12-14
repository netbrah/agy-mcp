//go:build linux || darwin

package supervisor

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/notify"
	"github.com/tphakala/agy-mcp/v2/internal/streamjson"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

func TestSupervisorPostsDoneWebhookAfterSentinels(t *testing.T) {
	// Clear umask so the 0600 check on jobstore.NotifiedFile tests our explicit mode.
	oldUmask := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(oldUmask) })
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	t.Setenv(hostEnvVar, "")

	const secret = "supervisor-webhook-secret"
	dir := t.TempDir()

	var (
		hits           atomic.Int32
		resultPresent  bool
		exitPresent    bool
		gotSig         string
		gotBody        []byte
		gotContentType string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		// AGENTS.md ordering contract: result.json and exit_code must already be
		// written before the completion webhook fires.
		_, resErr := os.Stat(jobstore.ResultPath(dir))
		_, exitErr := os.Stat(jobstore.ExitCodePath(dir))
		resultPresent = resErr == nil
		exitPresent = exitErr == nil
		gotContentType = r.Header.Get("Content-Type")
		gotSig = r.Header.Get(notify.SignatureHeader)
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	envPath := filepath.Join(t.TempDir(), "grok.env")
	envContent := "WEBHOOK_URL=" + srv.URL + "\nWEBHOOK_SECRET=" + secret + "\nBOT=grok-main\n"
	if err := os.WriteFile(envPath, []byte(envContent), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	longText := strings.Repeat("日", 3200)
	agy := testutil.WriteFakeAgy(t, testutil.FakeAgy{
		Stdout:         longText,
		ConversationID: "conv-done-1",
		Exit:           0,
	})
	meta := jobstore.Meta{
		ID:        "job-done-1",
		AgyPath:   agy,
		Args:      []string{"-p", "hi"},
		StartedAt: time.Now().Add(-2 * time.Second),
		Command:   "boost",
		HookEnv:   envPath,
	}
	writeMeta(t, dir, meta)

	if err := Run(dir); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("webhook hits = %d, want 1", got)
	}
	if !resultPresent || !exitPresent {
		t.Fatalf("ordering violated when webhook fired: result.json=%v, exit_code=%v", resultPresent, exitPresent)
	}
	if gotContentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", gotContentType)
	}
	if wantSig := notify.Sign(gotBody, secret); gotSig != wantSig {
		t.Fatalf("%s = %q, want %q", notify.SignatureHeader, gotSig, wantSig)
	}

	var payload notify.DonePayload
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatalf("unmarshal webhook body: %v", err)
	}
	if payload.Source != notify.Source || payload.Event != notify.EventDone || payload.Bot != "grok-main" ||
		payload.JobID != "job-done-1" || payload.Host != "bot" || payload.Mode != "boost" ||
		payload.ConversationID != "conv-done-1" || payload.Status != streamjson.StatusSuccess ||
		payload.ExitCode != 0 || payload.DurationS <= 0 {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	if utf8.RuneCountInString(payload.Final) != notify.MaxFinalRunes {
		t.Fatalf("final rune count = %d, want %d", utf8.RuneCountInString(payload.Final), notify.MaxFinalRunes)
	}
	if payload.Usage == nil || payload.Usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v, want total_tokens=15", payload.Usage)
	}

	fi, err := os.Stat(filepath.Join(dir, jobstore.NotifiedFile))
	if err != nil {
		t.Fatalf("stat %s: %v", jobstore.NotifiedFile, err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("%s perm = %o, want 600", jobstore.NotifiedFile, perm)
	}

	// Re-invoking notifyDone must not double-post once jobstore.NotifiedFile exists.
	notifyDone(dir, meta, nil, 0, io.Discard)
	if got := hits.Load(); got != 1 {
		t.Fatalf("webhook hits after second notifyDone = %d, want 1", got)
	}
}

func TestSupervisorPostsFailedWebhookWithCustomHost(t *testing.T) {
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	const secret = "failed-secret"
	var gotBody []byte
	var gotSig string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get(notify.SignatureHeader)
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	envPath := filepath.Join(t.TempDir(), "mac.env")
	if err := os.WriteFile(envPath, []byte("WEBHOOK_URL="+srv.URL+"\nWEBHOOK_SECRET="+secret+"\nBOT=mac-bot\n"), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	t.Setenv(hostEnvVar, "mac")

	dir := t.TempDir()
	agy := testutil.WriteFakeAgy(t, testutil.FakeAgy{
		Status:         streamjson.StatusError,
		ResultError:    "execution failed",
		ConversationID: "conv-fail-1",
		Exit:           1,
	})
	writeMeta(t, dir, jobstore.Meta{
		ID:        "job-fail-1",
		AgyPath:   agy,
		Args:      []string{"-p", "hi"},
		StartedAt: time.Now(),
		HookEnv:   envPath,
	})

	if err := Run(dir); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if wantSig := notify.Sign(gotBody, secret); gotSig != wantSig {
		t.Fatalf("%s = %q, want %q", notify.SignatureHeader, gotSig, wantSig)
	}
	var payload notify.DonePayload
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Event != notify.EventFailed || payload.Host != "mac" || payload.Mode != "plain" ||
		payload.Bot != "mac-bot" || payload.Status != streamjson.StatusError ||
		payload.ExitCode != 1 || payload.Final != "execution failed" {
		t.Fatalf("unexpected failed payload: %+v", payload)
	}
	if _, err := os.Stat(filepath.Join(dir, jobstore.NotifiedFile)); err != nil {
		t.Fatalf("expected %s after 204 response: %v", jobstore.NotifiedFile, err)
	}
}

func TestSupervisorWebhookFailureDoesNotChangeOutcome(t *testing.T) {
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	const secret = "must-not-appear-in-err"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	envPath := filepath.Join(t.TempDir(), "fail.env")
	if err := os.WriteFile(envPath, []byte("WEBHOOK_URL="+srv.URL+"\nWEBHOOK_SECRET="+secret+"\nBOT=b\n"), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	dir := t.TempDir()
	agy := testutil.WriteFakeAgy(t, testutil.FakeAgy{Stdout: "good answer", Exit: 0})
	writeMeta(t, dir, jobstore.Meta{
		ID:        "job-ok-hook-fail",
		AgyPath:   agy,
		Args:      []string{"-p", "hi"},
		StartedAt: time.Now(),
		HookEnv:   envPath,
	})

	if err := Run(dir); err != nil {
		t.Fatalf("Run failed because of webhook error: %v", err)
	}
	codeBytes, err := os.ReadFile(jobstore.ExitCodePath(dir))
	if err != nil || strings.TrimSpace(string(codeBytes)) != "0" {
		t.Fatalf("exit_code = %q, err=%v, want 0", codeBytes, err)
	}
	errBytes, err := os.ReadFile(jobstore.ErrPath(dir))
	if err != nil {
		t.Fatalf("read err file: %v", err)
	}
	if !strings.Contains(string(errBytes), "done webhook failed") {
		t.Fatalf("err file = %q, want webhook failure log", errBytes)
	}
	if strings.Contains(string(errBytes), secret) {
		t.Fatalf("err file leaked secret: %q", errBytes)
	}
	if _, err := os.Stat(filepath.Join(dir, jobstore.NotifiedFile)); !os.IsNotExist(err) {
		t.Fatalf("%s must not be written when webhook returns 403", jobstore.NotifiedFile)
	}
}

func TestSupervisorPostsFailedWebhookOnSpawnFailure(t *testing.T) {
	t.Setenv("AGYSUB_TEST_ALLOW_NOTIFY", "1")
	t.Setenv(hostEnvVar, "")
	const secret = "spawn-fail-secret"

	var (
		hits        atomic.Int32
		exitPresent bool
		gotSig      string
		gotBody     []byte
	)
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, err := os.Stat(jobstore.ExitCodePath(dir))
		exitPresent = err == nil
		gotSig = r.Header.Get(notify.SignatureHeader)
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	envPath := filepath.Join(t.TempDir(), "spawn-fail.env")
	if err := os.WriteFile(envPath, []byte("WEBHOOK_URL="+srv.URL+"\nWEBHOOK_SECRET="+secret+"\nBOT=grok\n"), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	writeMeta(t, dir, jobstore.Meta{
		ID:        "job-spawn-fail",
		AgyPath:   filepath.Join(t.TempDir(), "does-not-exist-agy"),
		Args:      []string{"-p", "hi"},
		StartedAt: time.Now(),
		HookEnv:   envPath,
	})

	if err := Run(dir); err == nil {
		t.Fatal("Run with missing AgyPath succeeded, want spawn error")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("webhook hits = %d, want 1", got)
	}
	if !exitPresent {
		t.Fatal("exit_code sentinel was not written before spawn-failure webhook fired")
	}
	if wantSig := notify.Sign(gotBody, secret); gotSig != wantSig {
		t.Fatalf("%s = %q, want %q", notify.SignatureHeader, gotSig, wantSig)
	}
	var payload notify.DonePayload
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Event != notify.EventFailed || payload.ExitCode != jobstore.ExitSpawnFail ||
		payload.Status != streamjson.StatusError || payload.JobID != "job-spawn-fail" {
		t.Fatalf("unexpected spawn-fail payload: %+v", payload)
	}
	if _, err := os.Stat(filepath.Join(dir, jobstore.NotifiedFile)); err != nil {
		t.Fatalf("expected %s after spawn-failure webhook 200: %v", jobstore.NotifiedFile, err)
	}
}
