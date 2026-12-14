//go:build !windows

package hookscripts

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/notify"
)

func TestMain(m *testing.M) {
	_ = os.Unsetenv("AGY_BOT_HOOK_ENV")
	_ = os.Unsetenv("AGY_BOT")
	_ = os.Unsetenv("AGY_BOT_HOOK_FROM_ENV")
	_ = os.Unsetenv("AGYBOT_JOB_DIR")
	os.Exit(m.Run())
}

type recordedWebhook struct {
	ContentType string
	Signature   string
	Body        []byte
}

func requireHookDeps(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"sh", "jq", "openssl", "curl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("skipping notify.sh test: %s not in PATH", bin)
		}
	}
}

func writeNotifyScript(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "notify.sh")
	if err := os.WriteFile(p, Notify, 0o700); err != nil {
		t.Fatalf("write notify.sh: %v", err)
	}
	return p
}

func runNotifyHook(t *testing.T, script string, stdin string, extraEnv []string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", script)
	cmd.Stdin = strings.NewReader(stdin)
	// Pass an explicit minimal environment (never os.Environ()) so notify.sh
	// tests can never inherit a real AGY_BOT_HOOK_ENV or AGYBOT_JOB_DIR.
	env := make([]string, 0, 2+len(extraEnv))
	env = append(env,
		"PATH="+os.Getenv("PATH"),
		"HOME="+t.TempDir(),
	)
	cmd.Env = append(env, extraEnv...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		t.Fatalf("notify.sh failed: %v (stderr=%q)", err, errBuf.String())
	}
	if errBuf.Len() != 0 {
		t.Fatalf("notify.sh wrote unexpected stderr: %q", errBuf.String())
	}
	got := strings.TrimSpace(out.String())
	if got != "{}" {
		t.Fatalf("notify.sh stdout = %q, want {}", out.String())
	}
	return got
}

func waitWebhook(t *testing.T, ch <-chan recordedWebhook) recordedWebhook {
	t.Helper()
	select {
	case req := <-ch:
		return req
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for notify.sh webhook POST")
		return recordedWebhook{}
	}
}

func assertNoWebhook(t *testing.T, ch <-chan recordedWebhook, wait time.Duration) {
	t.Helper()
	select {
	case req := <-ch:
		t.Fatalf("unexpected webhook POST received: %s", string(req.Body))
	case <-time.After(wait):
	}
}

func TestNotifyHookNoEnvOrUnreadableExitsQuietly(t *testing.T) {
	requireHookDeps(t)
	script := writeNotifyScript(t)

	// Unset AGY_BOT_HOOK_ENV
	runNotifyHook(t, script, `{"conversationId":"c1","rootConversationId":"c1","fullyIdle":true}`, nil)

	// Unreadable/missing AGY_BOT_HOOK_ENV
	runNotifyHook(t, script, `{"conversationId":"c1","rootConversationId":"c1","fullyIdle":true}`,
		[]string{"AGY_BOT_HOOK_ENV=" + filepath.Join(t.TempDir(), "missing.env")})

	// Directory AGY_BOT_HOOK_ENV must exit cleanly with empty stderr
	runNotifyHook(t, script, `{"conversationId":"c1","rootConversationId":"c1","fullyIdle":true}`,
		[]string{"AGY_BOT_HOOK_ENV=" + t.TempDir()})

	// Malformed stdin JSON with valid env still prints {} and exits 0
	envPath := filepath.Join(t.TempDir(), "bot.env")
	if err := os.WriteFile(envPath, []byte("WEBHOOK_URL= # commented out\nWEBHOOK_SECRET=s\nBOT=b\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	runNotifyHook(t, script, "not-json", []string{"AGY_BOT_HOOK_ENV=" + envPath})
	// Non-string payload fields must not emit jq stderr errors
	runNotifyHook(t, script, `{"conversationId":"c1","rootConversationId":"c1","fullyIdle":true,"prompt":{"text":"obj"},"model":42}`,
		[]string{"AGY_BOT_HOOK_ENV=" + envPath})
}

func TestNotifyHookJobModeEventsAndRateLimit(t *testing.T) {
	requireHookDeps(t)
	script := writeNotifyScript(t)

	const secret = "hook$job;secret#1"
	received := make(chan recordedWebhook, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- recordedWebhook{
			ContentType: r.Header.Get("Content-Type"),
			Signature:   r.Header.Get(notify.SignatureHeader),
			Body:        body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	envPath := filepath.Join(t.TempDir(), "bot.env")
	// Exercise unquoted query string (&), quoted secret with special chars, and comments.
	envFile := "# comment\nWEBHOOK_URL=" + srv.URL + "?a=1&b=2 # trailing comment\nexport WEBHOOK_SECRET='" + secret + "'\nBOT=\"grok-hook\"\n"
	if err := os.WriteFile(envPath, []byte(envFile), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	jobDir := t.TempDir()
	metaBytes, _ := json.Marshal(jobstore.Meta{ID: "job-hook-1"})
	if err := os.WriteFile(jobstore.MetaPath(jobDir), metaBytes, 0o600); err != nil {
		t.Fatalf("write meta: %v", err)
	}
	hookEnv := []string{
		"AGY_BOT_HOOK_ENV=" + envPath,
		"AGYBOT_JOB_DIR=" + jobDir,
	}

	// 1. Worker stop (conversationId != rootConversationId): writes event and posts progress.
	runNotifyHook(t, script, `{"conversationId":"worker-1","rootConversationId":"root-1","terminationReason":"DONE","fullyIdle":true}`, hookEnv)
	req1 := waitWebhook(t, received)
	if req1.ContentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", req1.ContentType)
	}
	if wantSig := notify.Sign(req1.Body, secret); req1.Signature != wantSig {
		t.Fatalf("%s = %q, want %q", notify.SignatureHeader, req1.Signature, wantSig)
	}
	var prog1 notify.ProgressPayload
	if err := json.Unmarshal(req1.Body, &prog1); err != nil {
		t.Fatalf("unmarshal progress1: %v", err)
	}
	if prog1.Source != notify.Source || prog1.Event != notify.EventProgress || prog1.Bot != "grok-hook" ||
		prog1.JobID != "job-hook-1" || prog1.ConversationID != "worker-1" || prog1.Kind != notify.KindWorkerStop ||
		prog1.Summary == "" {
		t.Fatalf("unexpected progress1 payload: %+v", prog1)
	}

	// 2. TERMINAL_CUSTOM_HOOK on root within 60s: still classified as worker_stop and logged,
	//    but webhook post is rate-limited by .last_progress.
	runNotifyHook(t, script, `{"conversationId":"root-1","rootConversationId":"root-1","terminationReason":"TERMINAL_CUSTOM_HOOK","fullyIdle":true}`, hookEnv)
	assertNoWebhook(t, received, 250*time.Millisecond)

	// 3. Root stop with fullyIdle == true (both explicit rootConversationId and
	//    empty-string rootConversationId): must be ignored (supervisor sends done).
	runNotifyHook(t, script, `{"conversationId":"root-1","rootConversationId":"root-1","terminationReason":"DONE","fullyIdle":true}`, hookEnv)
	assertNoWebhook(t, received, 250*time.Millisecond)
	runNotifyHook(t, script, `{"conversationId":"root-1","rootConversationId":"","terminationReason":"DONE","fullyIdle":true}`, hookEnv)
	assertNoWebhook(t, received, 250*time.Millisecond)

	// 4. Expire .last_progress past 60s and send root stop with fullyIdle == false -> leader_paused.
	oldTS := strconv.FormatInt(time.Now().Unix()-120, 10) + "\n"
	if err := os.WriteFile(filepath.Join(jobDir, ".last_progress"), []byte(oldTS), 0o600); err != nil {
		t.Fatalf("backdate .last_progress: %v", err)
	}
	runNotifyHook(t, script, `{"conversationId":"root-1","rootConversationId":"root-1","terminationReason":"WAITING_USER","fullyIdle":false}`, hookEnv)
	req2 := waitWebhook(t, received)
	if wantSig := notify.Sign(req2.Body, secret); req2.Signature != wantSig {
		t.Fatalf("progress2 sig = %q, want %q", req2.Signature, wantSig)
	}
	var prog2 notify.ProgressPayload
	if err := json.Unmarshal(req2.Body, &prog2); err != nil {
		t.Fatalf("unmarshal progress2: %v", err)
	}
	if prog2.Kind != notify.KindLeaderPaused || prog2.ConversationID != "root-1" {
		t.Fatalf("unexpected progress2 payload: %+v", prog2)
	}

	// Verify events.ndjson and .last_progress were created owner-only (0600).
	for _, name := range []string{jobstore.EventsFile, ".last_progress"} {
		fi, err := os.Stat(filepath.Join(jobDir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%s perm = %o, want 600", name, perm)
		}
	}

	// Verify events.ndjson has exactly 3 lines (worker_stop, worker_stop, leader_paused)
	// and does NOT include the ignored root fullyIdle:true stop.
	evBytes, err := os.ReadFile(filepath.Join(jobDir, jobstore.EventsFile))
	if err != nil {
		t.Fatalf("read %s: %v", jobstore.EventsFile, err)
	}
	lines := strings.Split(strings.TrimSpace(string(evBytes)), "\n")
	if len(lines) != 3 {
		t.Fatalf("events.ndjson line count = %d, want 3:\n%s", len(lines), string(evBytes))
	}

	type eventLine struct {
		TS             string `json:"ts"`
		Kind           string `json:"kind"`
		ConversationID string `json:"conversation_id"`
		Root           string `json:"root"`
		Reason         string `json:"reason"`
		FullyIdle      *bool  `json:"fully_idle"`
	}
	wantKinds := []string{notify.KindWorkerStop, notify.KindWorkerStop, notify.KindLeaderPaused}
	wantConvs := []string{"worker-1", "root-1", "root-1"}
	wantIdle := []bool{true, true, false}
	for i, line := range lines {
		var ev eventLine
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("unmarshal event[%d]: %v (line=%q)", i, err, line)
		}
		if ev.TS == "" || ev.Kind != wantKinds[i] || ev.ConversationID != wantConvs[i] ||
			ev.Root != "root-1" || ev.FullyIdle == nil || *ev.FullyIdle != wantIdle[i] {
			t.Fatalf("event[%d] = %+v", i, ev)
		}
	}
}

func TestNotifyHookLegacyMode(t *testing.T) {
	requireHookDeps(t)
	script := writeNotifyScript(t)

	const secret = "legacy-hook-secret"
	received := make(chan recordedWebhook, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- recordedWebhook{
			ContentType: r.Header.Get("Content-Type"),
			Signature:   r.Header.Get(notify.SignatureHeader),
			Body:        body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	envPath := filepath.Join(t.TempDir(), "legacy.env")
	if err := os.WriteFile(envPath, []byte("WEBHOOK_URL="+srv.URL+"\nWEBHOOK_SECRET="+secret+"\nBOT=human-bot\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	hookEnv := []string{"AGY_BOT_HOOK_ENV=" + envPath}

	// Build a trajectory transcript with multiple PLANNER_RESPONSE steps and a >3000-char last response.
	longFinal := "FINAL:" + strings.Repeat("x", 3500)
	transcriptPath := filepath.Join(t.TempDir(), "transcript.json")
	transcript := map[string]any{
		"steps": []map[string]any{
			{"type": "CORTEX_STEP_TYPE_USER_INPUT", "userInput": map[string]any{"userResponse": "from transcript"}},
			{"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "plannerResponse": map[string]any{"response": "earlier answer"}},
			{"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "plannerResponse": map[string]any{"response": ""}},
			{"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "plannerResponse": map[string]any{"response": longFinal}},
		},
	}
	tb, _ := json.Marshal(transcript)
	if err := os.WriteFile(transcriptPath, tb, 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	longPrompt := "PROMPT:" + strings.Repeat("p", 400)
	stopPayload, _ := json.Marshal(map[string]any{
		"conversationId":     "root-legacy",
		"rootConversationId": "root-legacy",
		"fullyIdle":          true,
		"cwd":                "/tmp/project",
		"model":              "gemini-4-neon-high",
		"terminationReason":  "DONE",
		"prompt":             longPrompt,
		"transcriptPath":     transcriptPath,
	})

	// 1. Root + fullyIdle:true -> posts legacy done payload.
	runNotifyHook(t, script, string(stopPayload), hookEnv)
	req := waitWebhook(t, received)
	if wantSig := notify.Sign(req.Body, secret); req.Signature != wantSig {
		t.Fatalf("%s = %q, want %q", notify.SignatureHeader, req.Signature, wantSig)
	}
	var legacy struct {
		Source         string `json:"source"`
		Event          string `json:"event"`
		Bot            string `json:"bot"`
		ConversationID string `json:"conversation_id"`
		Cwd            string `json:"cwd"`
		Model          string `json:"model"`
		Reason         string `json:"reason"`
		Prompt         string `json:"prompt"`
		Final          string `json:"final"`
	}
	if err := json.Unmarshal(req.Body, &legacy); err != nil {
		t.Fatalf("unmarshal legacy payload: %v", err)
	}
	if legacy.Source != "agy-stop-hook" || legacy.Event != "done" || legacy.Bot != "human-bot" ||
		legacy.ConversationID != "root-legacy" || legacy.Cwd != "/tmp/project" ||
		legacy.Model != "gemini-4-neon-high" || legacy.Reason != "DONE" {
		t.Fatalf("unexpected legacy payload: %+v", legacy)
	}
	if utf8.RuneCountInString(legacy.Prompt) != 300 || !strings.HasPrefix(legacy.Prompt, "PROMPT:") {
		t.Fatalf("prompt len=%d prefix=%q, want 300 chars starting with PROMPT:", utf8.RuneCountInString(legacy.Prompt), legacy.Prompt[:min(10, len(legacy.Prompt))])
	}
	if utf8.RuneCountInString(legacy.Final) != 3000 || !strings.HasPrefix(legacy.Final, "FINAL:") {
		t.Fatalf("final len=%d prefix=%q, want 3000 chars starting with FINAL:", utf8.RuneCountInString(legacy.Final), legacy.Final[:min(10, len(legacy.Final))])
	}

	// 2. Worker stop (conversationId != rootConversationId): ignored in legacy mode.
	runNotifyHook(t, script, `{"conversationId":"w-1","rootConversationId":"root-legacy","fullyIdle":true}`, hookEnv)
	assertNoWebhook(t, received, 250*time.Millisecond)

	// 3. Root with fullyIdle == false: ignored in legacy mode.
	runNotifyHook(t, script, `{"conversationId":"root-legacy","rootConversationId":"root-legacy","fullyIdle":false}`, hookEnv)
	assertNoWebhook(t, received, 250*time.Millisecond)

	// 4. JSONL transcript with omitted fullyIdle and prompt extracted from transcript.
	jsonlPath := filepath.Join(t.TempDir(), "transcript.jsonl")
	jsonl := strings.Join([]string{
		`{"type":"USER_INPUT","text":"jsonl prompt"}`,
		`{"type":"PLANNER_RESPONSE","response":"first response"}`,
		`{"type":"PLANNER_RESPONSE","response":"last jsonl response"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(jsonlPath, []byte(jsonl), 0o600); err != nil {
		t.Fatalf("write jsonl transcript: %v", err)
	}
	jsonlPayload, _ := json.Marshal(map[string]any{
		"conversationId":     "root-jsonl",
		"rootConversationId": "root-jsonl",
		"transcriptPath":     jsonlPath,
	})
	runNotifyHook(t, script, string(jsonlPayload), hookEnv)
	reqJSONL := waitWebhook(t, received)
	if wantSig := notify.Sign(reqJSONL.Body, secret); reqJSONL.Signature != wantSig {
		t.Fatalf("jsonl sig = %q, want %q", reqJSONL.Signature, wantSig)
	}
	var legacyJSONL struct {
		Prompt string `json:"prompt"`
		Final  string `json:"final"`
	}
	if err := json.Unmarshal(reqJSONL.Body, &legacyJSONL); err != nil {
		t.Fatalf("unmarshal jsonl legacy payload: %v", err)
	}
	if legacyJSONL.Prompt != "jsonl prompt" || legacyJSONL.Final != "last jsonl response" {
		t.Fatalf("jsonl legacy payload = %+v, want prompt=%q final=%q", legacyJSONL, "jsonl prompt", "last jsonl response")
	}

	// 5. Empty-string rootConversationId falls back to conversationId (treated as root).
	runNotifyHook(t, script, `{"conversationId":"root-empty-root","rootConversationId":"","fullyIdle":true,"response":"ok"}`, hookEnv)
	reqEmptyRoot := waitWebhook(t, received)
	if wantSig := notify.Sign(reqEmptyRoot.Body, secret); reqEmptyRoot.Signature != wantSig {
		t.Fatalf("empty-root sig = %q, want %q", reqEmptyRoot.Signature, wantSig)
	}
}

func TestNotifyHookEnvParsingParityWithGo(t *testing.T) {
	requireHookDeps(t)
	script := writeNotifyScript(t)

	received := make(chan recordedWebhook, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- recordedWebhook{
			ContentType: r.Header.Get("Content-Type"),
			Signature:   r.Header.Get(notify.SignatureHeader),
			Body:        body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Double-quoted secret with escaped quotes, backslash, dollar, and hash must
	// parse identically in notify.sh and Go's notify.LoadEnv.
	envPath := filepath.Join(t.TempDir(), "parity.env")
	envContent := strings.Join([]string{
		"WEBHOOK_URL=" + srv.URL + "#frag # comment",
		`export WEBHOOK_SECRET="sec\"ret\\\$123#keep"`,
		`BOT="grok\"bot"`,
	}, "\r\n") + "\r\n"
	if err := os.WriteFile(envPath, []byte(envContent), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}
	goEnv, err := notify.LoadEnv(envPath)
	if err != nil {
		t.Fatalf("notify.LoadEnv: %v", err)
	}

	runNotifyHook(t, script, `{"conversationId":"c1","rootConversationId":"c1","fullyIdle":true,"response":"hi"}`,
		[]string{"AGY_BOT_HOOK_ENV=" + envPath})
	req := waitWebhook(t, received)
	if wantSig := notify.Sign(req.Body, goEnv.WebhookSecret); req.Signature != wantSig {
		t.Fatalf("notify.sh sig = %q, want Go notify.Sign = %q (secret=%q)", req.Signature, wantSig, goEnv.WebhookSecret)
	}
	var got struct {
		Bot string `json:"bot"`
	}
	if err := json.Unmarshal(req.Body, &got); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if got.Bot != goEnv.Bot {
		t.Fatalf("notify.sh bot = %q, want Go LoadEnv bot = %q", got.Bot, goEnv.Bot)
	}
}

func TestNotifyHookDoesNotBlockOnSlowWebhook(t *testing.T) {
	requireHookDeps(t)
	script := writeNotifyScript(t)

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-time.After(3 * time.Second):
		}
		w.WriteHeader(http.StatusOK)
	}))
	// LIFO: release handler BEFORE srv.Close waits for active connections.
	defer srv.Close()
	defer close(release)

	envPath := filepath.Join(t.TempDir(), "slow.env")
	if err := os.WriteFile(envPath, []byte("WEBHOOK_URL="+srv.URL+"\nWEBHOOK_SECRET=s\nBOT=b\n"), 0o600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	start := time.Now()
	runNotifyHook(t, script, `{"conversationId":"r1","rootConversationId":"r1","fullyIdle":true}`,
		[]string{"AGY_BOT_HOOK_ENV=" + envPath})
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("notify.sh blocked for %v waiting on slow webhook", elapsed)
	}
	// Confirm the background curl actually reached the server (test cannot pass vacuously).
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background webhook request never reached slow server")
	}
}

func TestNotifyHookRejectsLooseEnvFile(t *testing.T) {
	requireHookDeps(t)
	script := writeNotifyScript(t)
	envPath := filepath.Join(t.TempDir(), "loose.env")
	if err := os.WriteFile(envPath, []byte("WEBHOOK_URL=http://127.0.0.1/hook\nWEBHOOK_SECRET=s\nBOT=b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", script)
	cmd.Stdin = strings.NewReader(`{"conversationId":"c1","rootConversationId":"c1","fullyIdle":true}`)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"AGY_BOT_HOOK_ENV=" + envPath,
	}
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		t.Fatalf("notify.sh failed: %v", err)
	}
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("stdout = %q, want {}", out.String())
	}
	if !strings.Contains(errBuf.String(), "mode 600") {
		t.Fatalf("stderr = %q, want a mode 600 refusal", errBuf.String())
	}
}
