// Package notify loads per-bot webhook configuration, signs payloads with
// HMAC-SHA256, and posts completion and progress events (SPEC.md).
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/streamjson"
)

const (
	// Source identifies webhook payloads emitted by the agy-sub supervisor and
	// job-mode hook scripts.
	Source = "agy-sub"

	// Event values for DonePayload and ProgressPayload.
	EventDone     = "done"
	EventFailed   = "failed"
	EventProgress = "progress"

	// Kind values for ProgressPayload.
	KindWorkerStop     = "worker_stop"
	KindLeaderPaused   = "leader_paused"
	KindSteerDelivered = "steer_delivered"

	// SignatureHeader carries the HMAC-SHA256 signature of the raw JSON body.
	SignatureHeader = "X-Hub-Signature-256"

	// MaxFinalRunes caps DonePayload.Final so large agent responses stay within
	// the webhook size contract.
	MaxFinalRunes = 3000

	defaultTimeout = 10 * time.Second
	maxAttempts    = 3
	initialBackoff = 500 * time.Millisecond
)

// ErrMissingWebhookURL is returned by Post when Env.WebhookURL is empty.
var ErrMissingWebhookURL = errors.New("notify: missing WEBHOOK_URL")

// HTTPStatusError is returned when the webhook endpoint responds with a
// non-2xx HTTP status code.
type HTTPStatusError struct {
	StatusCode int
}

// Error implements the error interface.
func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("notify: webhook returned HTTP %d", e.StatusCode)
}

// Env holds the webhook destination and signing credentials parsed from a
// shell-style per-bot env file (for example ~/.config/agy-bot-hook/<bot>.env).
type Env struct {
	WebhookURL    string
	WebhookSecret string
	Bot           string
}

// String formats Env with WebhookSecret redacted so logging an Env value never
// leaks credentials.
func (e Env) String() string {
	secret := ""
	if e.WebhookSecret != "" {
		secret = "[REDACTED]"
	}
	return fmt.Sprintf("Env{WebhookURL:%q, Bot:%q, WebhookSecret:%s}", e.WebhookURL, e.Bot, secret)
}

// GoString redacts WebhookSecret for %#v formatting as well.
func (e Env) GoString() string {
	return e.String()
}

// DonePayload is posted by the supervisor once a job reaches a terminal state
// (SPEC.md).
type DonePayload struct {
	Source         string            `json:"source"`
	Event          string            `json:"event"`
	Bot            string            `json:"bot"`
	JobID          string            `json:"job_id"`
	Host           string            `json:"host"`
	Mode           string            `json:"mode"`
	ConversationID string            `json:"conversation_id"`
	Status         string            `json:"status"`
	ExitCode       int               `json:"exit_code"`
	DurationS      float64           `json:"duration_s"`
	Final          string            `json:"final"`
	Usage          *streamjson.Usage `json:"usage,omitempty"`
}

// ProgressPayload is posted when a running job emits a notable intermediate
// event such as a worker stop, leader pause, or delivered steer (SPEC.md).
type ProgressPayload struct {
	Source         string `json:"source"`
	Event          string `json:"event"`
	Bot            string `json:"bot"`
	JobID          string `json:"job_id"`
	ConversationID string `json:"conversation_id"`
	Kind           string `json:"kind"`
	Summary        string `json:"summary"`
}

// LoadEnv reads and parses a shell-style env file containing KEY=value lines,
// optional single or double quotes, optional leading "export", and # comments.
// It extracts WEBHOOK_URL, WEBHOOK_SECRET, and BOT and ignores other keys.
// On POSIX the file must be mode 600; a looser mode is refused before the
// file is read.
func LoadEnv(path string) (Env, error) {
	if err := requireMode600(path); err != nil {
		return Env{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Env{}, fmt.Errorf("notify: read env file %q: %w", path, err)
	}
	return parseEnv(data), nil
}

func parseEnv(data []byte) Env {
	var env Env
	for rawLine := range strings.SplitSeq(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "export"); ok && len(rest) > 0 && (rest[0] == ' ' || rest[0] == '\t') {
			line = strings.TrimSpace(rest)
		}
		key, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val := parseEnvValue(rawVal)
		switch key {
		case "WEBHOOK_URL":
			env.WebhookURL = val
		case "WEBHOOK_SECRET":
			env.WebhookSecret = val
		case "BOT":
			env.Bot = val
		}
	}
	return env
}

// parseEnvValue unquotes a single shell-style env value. Single quotes keep
// their contents verbatim; double quotes interpret common backslash escapes;
// unquoted values strip trailing whitespace and an inline # comment only when
// preceded by whitespace (matching POSIX sh so # inside a URL or secret stays
// intact).
func parseEnvValue(raw string) string {
	s := strings.TrimLeft(raw, " \t")
	if s == "" {
		return ""
	}
	hadLeadingSpace := len(s) < len(raw)
	switch s[0] {
	case '\'':
		if end := strings.IndexByte(s[1:], '\''); end >= 0 {
			return s[1 : 1+end]
		}
		return strings.TrimRight(s[1:], " \t")
	case '"':
		var b strings.Builder
		b.Grow(len(s))
		for i := 1; i < len(s); i++ {
			c := s[i]
			if c == '"' {
				return b.String()
			}
			if c == '\\' && i+1 < len(s) {
				i++
				switch s[i] {
				case '"', '\\', '$':
					b.WriteByte(s[i])
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte('\\')
					b.WriteByte(s[i])
				}
				continue
			}
			b.WriteByte(c)
		}
		return b.String()
	default:
		if s[0] == '#' && hadLeadingSpace {
			return ""
		}
		for i := range len(s) {
			if s[i] == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
				s = s[:i]
				break
			}
		}
		return strings.TrimRight(s, " \t")
	}
}

// Sign returns the webhook signature header value "sha256=<hex hmac-sha256>"
// over body keyed with secret.
func Sign(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// TruncateRunes returns at most the first maxRunes Unicode code points of s,
// never splitting a multi-byte UTF-8 character.
func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if len(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

// Post marshals payload as JSON and sends an HTTP POST to env.WebhookURL with
// Content-Type: application/json and X-Hub-Signature-256 headers. Each attempt
// uses a 10s timeout, with up to 3 attempts and exponential backoff on network
// errors and 5xx responses. 4xx responses are not retried.
func Post(ctx context.Context, env Env, payload any) error {
	client := &http.Client{Timeout: defaultTimeout}
	return post(ctx, client, env, payload, defaultBackoff)
}

func defaultBackoff(attempt int) time.Duration {
	return initialBackoff << attempt
}

func post(ctx context.Context, client *http.Client, env Env, payload any, backoff func(attempt int) time.Duration) error {
	webhookURL := strings.TrimSpace(env.WebhookURL)
	if webhookURL == "" {
		return ErrMissingWebhookURL
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("notify: marshal payload: %w", err)
	}
	sig := Sign(body, env.WebhookSecret)

	var lastErr error
	for attempt := range maxAttempts {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("notify: build request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(SignatureHeader, sig)

		resp, err := client.Do(req)
		if err == nil {
			status := resp.StatusCode
			_ = resp.Body.Close()
			if status >= http.StatusOK && status < http.StatusMultipleChoices {
				return nil
			}
			lastErr = &HTTPStatusError{StatusCode: status}
			if status < http.StatusInternalServerError {
				// 4xx (and any unexpected 1xx/3xx) are terminal: do not retry.
				return lastErr
			}
		} else {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = fmt.Errorf("notify: post webhook: %w", err)
		}

		if attempt+1 < maxAttempts {
			if err := sleepContext(ctx, backoff(attempt)); err != nil {
				return err
			}
		}
	}
	return lastErr
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
