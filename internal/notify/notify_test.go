package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/tphakala/agy-mcp/v2/internal/streamjson"
)

func TestMain(m *testing.M) {
	_ = os.Unsetenv("AGY_BOT_HOOK_ENV")
	_ = os.Unsetenv("AGY_BOT")
	_ = os.Unsetenv("AGY_BOT_HOOK_FROM_ENV")
	_ = os.Unsetenv("AGYBOT_JOB_DIR")
	os.Exit(m.Run())
}

func TestLoadEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bot.env")
	content := strings.Join([]string{
		"# per-bot webhook configuration",
		"",
		"  # indented comment",
		"WEBHOOK_URL=https://hooks.example.com/bot#frag # trailing comment",
		`export WEBHOOK_SECRET="sec\"ret\\123#keep"`,
		"BOT='grok-alpha' # single-quoted",
		"UNRELATED_KEY=ignored",
		"MALFORMED_LINE_WITHOUT_EQUALS",
	}, "\r\n") + "\r\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	got, err := LoadEnv(path)
	if err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
	want := Env{
		WebhookURL:    "https://hooks.example.com/bot#frag",
		WebhookSecret: `sec"ret\123#keep`,
		Bot:           "grok-alpha",
	}
	if got != want {
		t.Fatalf("LoadEnv = %+v, want %+v", got, want)
	}

	// Empty value followed by whitespace and a # comment must parse as empty,
	// whereas a # immediately after = (no whitespace) is part of the value.
	commentPath := filepath.Join(dir, "comment.env")
	commentContent := "WEBHOOK_URL= # placeholder\nWEBHOOK_SECRET=#raw-hash\nBOT=\t# empty\n"
	if err := os.WriteFile(commentPath, []byte(commentContent), 0o600); err != nil {
		t.Fatalf("write comment env file: %v", err)
	}
	gotComment, err := LoadEnv(commentPath)
	if err != nil {
		t.Fatalf("LoadEnv(comment): %v", err)
	}
	wantComment := Env{
		WebhookURL:    "",
		WebhookSecret: "#raw-hash",
		Bot:           "",
	}
	if gotComment != wantComment {
		t.Fatalf("LoadEnv(comment) = %+v, want %+v", gotComment, wantComment)
	}
}

func TestLoadEnvMissingFile(t *testing.T) {
	_, err := LoadEnv(filepath.Join(t.TempDir(), "missing.env"))
	if err == nil {
		t.Fatal("LoadEnv(missing) succeeded, want error")
	}
}

func TestEnvRedactsSecret(t *testing.T) {
	const secret = "super-secret-token-value"
	env := Env{
		WebhookURL:    "https://hooks.example.com/bot",
		WebhookSecret: secret,
		Bot:           "grok",
	}
	for _, formatted := range []string{env.String(), fmt.Sprintf("%v", env), fmt.Sprintf("%#v", env)} {
		if strings.Contains(formatted, secret) {
			t.Fatalf("formatted Env leaked secret: %q", formatted)
		}
		if !strings.Contains(formatted, "[REDACTED]") {
			t.Fatalf("formatted Env missing redaction marker: %q", formatted)
		}
	}
}

func TestSign(t *testing.T) {
	// Cross-checked with: printf '%s' '{"a":1}' | openssl dgst -sha256 -hmac 'mysecret'
	body := []byte(`{"a":1}`)
	if got, want := Sign(body, "mysecret"), "sha256=1731f916fda95877b9a13a23fad534f9e6108a6051a8357360c38298832d3811"; got != want {
		t.Fatalf("Sign(mysecret) = %q, want %q", got, want)
	}
	// Cross-checked with: printf '%s' '{"a":1}' | openssl dgst -sha256 -hmac ''
	if got, want := Sign(body, ""), "sha256=e0baad27ae5335a93e2979e6693e7630de7d66b4d5bfd687cdbf1f0018f79cb8"; got != want {
		t.Fatalf("Sign(empty) = %q, want %q", got, want)
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := TruncateRunes("hello", 10); got != "hello" {
		t.Fatalf("TruncateRunes short = %q", got)
	}
	if got := TruncateRunes("hello", 5); got != "hello" {
		t.Fatalf("TruncateRunes exact = %q", got)
	}
	if got := TruncateRunes("abcdef", 3); got != "abc" {
		t.Fatalf("TruncateRunes ascii = %q", got)
	}
	// Each rune is 3 or 4 bytes in UTF-8.
	multi := "a日本語🎉b"
	got := TruncateRunes(multi, 4)
	if got != "a日本語" || !utf8.ValidString(got) {
		t.Fatalf("TruncateRunes multibyte = %q (valid=%v), want %q", got, utf8.ValidString(got), "a日本語")
	}
	if got := TruncateRunes("abc", 0); got != "" {
		t.Fatalf("TruncateRunes zero = %q", got)
	}
}

func TestPostDonePayloadAndSignature(t *testing.T) {
	const secret = "webhook-test-secret"
	var (
		gotMethod      string
		gotContentType string
		gotSig         string
		gotBody        []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		gotSig = r.Header.Get(SignatureHeader)
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	payload := DonePayload{
		Source:         Source,
		Event:          EventDone,
		Bot:            "grok",
		JobID:          "job-123",
		Host:           "bot",
		Mode:           "boost",
		ConversationID: "conv-1",
		Status:         streamjson.StatusSuccess,
		ExitCode:       0,
		DurationS:      12.5,
		Final:          "all done",
		Usage:          &streamjson.Usage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
	}
	env := Env{WebhookURL: srv.URL, WebhookSecret: secret, Bot: "grok"}
	if err := Post(t.Context(), env, payload); err != nil {
		t.Fatalf("Post: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q, want POST", gotMethod)
	}
	if gotContentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", gotContentType)
	}
	if wantSig := Sign(gotBody, secret); gotSig != wantSig {
		t.Fatalf("%s = %q, want %q", SignatureHeader, gotSig, wantSig)
	}

	var decoded DonePayload
	if err := json.Unmarshal(gotBody, &decoded); err != nil {
		t.Fatalf("unmarshal posted body: %v", err)
	}
	if decoded.Source != Source || decoded.Event != EventDone || decoded.JobID != "job-123" ||
		decoded.Mode != "boost" || decoded.Final != "all done" || decoded.Usage == nil || decoded.Usage.TotalTokens != 150 {
		t.Fatalf("decoded payload = %+v", decoded)
	}
}

func TestPostProgressPayload(t *testing.T) {
	const secret = "prog-secret"
	var gotBody []byte
	var gotSig string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get(SignatureHeader)
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	payload := ProgressPayload{
		Source:         Source,
		Event:          EventProgress,
		Bot:            "grok",
		JobID:          "job-456",
		ConversationID: "worker-1",
		Kind:           KindWorkerStop,
		Summary:        "worker stopped",
	}
	if err := Post(t.Context(), Env{WebhookURL: srv.URL, WebhookSecret: secret, Bot: "grok"}, payload); err != nil {
		t.Fatalf("Post: %v", err)
	}
	if wantSig := Sign(gotBody, secret); gotSig != wantSig {
		t.Fatalf("sig = %q, want %q", gotSig, wantSig)
	}
	var decoded ProgressPayload
	if err := json.Unmarshal(gotBody, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded != payload {
		t.Fatalf("decoded = %+v, want %+v", decoded, payload)
	}
}

func TestPostRetries5xxThenSucceeds(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	err := post(t.Context(), srv.Client(), Env{WebhookURL: srv.URL, WebhookSecret: "s"}, map[string]string{"ok": "1"}, func(int) time.Duration {
		return time.Millisecond
	})
	if err != nil {
		t.Fatalf("post returned %v, want nil after 3rd attempt", err)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
}

func TestPostExhausts5xxRetries(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	err := post(t.Context(), srv.Client(), Env{WebhookURL: srv.URL, WebhookSecret: "s"}, map[string]string{"ok": "1"}, func(int) time.Duration {
		return time.Millisecond
	})
	statusErr, ok := errors.AsType[*HTTPStatusError](err)
	if !ok || statusErr.StatusCode != http.StatusBadGateway {
		t.Fatalf("err = %v, want HTTPStatusError(502)", err)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
}

func TestPostDoesNotRetry4xx(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	err := post(t.Context(), srv.Client(), Env{WebhookURL: srv.URL, WebhookSecret: "s"}, map[string]string{"ok": "1"}, func(int) time.Duration {
		return time.Millisecond
	})
	statusErr, ok := errors.AsType[*HTTPStatusError](err)
	if !ok || statusErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("err = %v, want HTTPStatusError(401)", err)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1 (no retry on 4xx)", got)
	}
}

func TestPostRetriesNetworkErrorsAndNeverLeaksSecret(t *testing.T) {
	const secret = "never-log-this-secret"
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := srv.URL
	srv.Close()

	var backoffs int
	err := post(t.Context(), &http.Client{Timeout: time.Second}, Env{WebhookURL: closedURL, WebhookSecret: secret}, map[string]string{"k": "v"}, func(int) time.Duration {
		backoffs++
		return time.Millisecond
	})
	if err == nil {
		t.Fatal("post to closed server succeeded, want error")
	}
	if backoffs != maxAttempts-1 {
		t.Fatalf("backoffs = %d, want %d (3 attempts total)", backoffs, maxAttempts-1)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestPostMissingWebhookURL(t *testing.T) {
	err := Post(t.Context(), Env{Bot: "grok"}, map[string]string{"k": "v"})
	if !errors.Is(err, ErrMissingWebhookURL) {
		t.Fatalf("err = %v, want ErrMissingWebhookURL", err)
	}
}

func TestPostRespectsContextCancelDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		cancel()
	}))
	defer srv.Close()

	err := post(ctx, srv.Client(), Env{WebhookURL: srv.URL, WebhookSecret: "s"}, map[string]string{"k": "v"}, func(int) time.Duration {
		return time.Minute
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
}

func TestPostRetriesPerAttemptTimeout(t *testing.T) {
	var attempts atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			select {
			case <-release:
			case <-time.After(time.Second):
			}
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	defer close(release)

	client := &http.Client{Timeout: 50 * time.Millisecond}
	err := post(t.Context(), client, Env{WebhookURL: srv.URL, WebhookSecret: "s"}, map[string]string{"ok": "1"}, func(int) time.Duration {
		return time.Millisecond
	})
	if err != nil {
		t.Fatalf("post after timeout retry returned %v, want nil", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
}
