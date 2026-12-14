package supervisor

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/notify"
	"github.com/tphakala/agy-mcp/v2/internal/streamjson"
)

const (
	hostEnvVar    = "AGYSUB_HOST"
	defaultHost   = "bot"
	defaultMode   = "plain"
	notifyTimeout = 45 * time.Second
)

// resolveHookEnv returns the env file path for webhook delivery. Only the job's
// own Meta.HookEnv counts: the tool/CLI layer resolves any server-wide default
// into the meta at start. The supervisor never falls back to its inherited
// AGY_BOT_HOOK_ENV, so test binaries (and build agents) that inherit a real bot
// env cannot post to a real webhook. Under go test, delivery additionally needs
// AGYSUB_TEST_ALLOW_NOTIFY=1 (tests point it at an httptest server).
func resolveHookEnv(m jobstore.Meta) string {
	if testing.Testing() && os.Getenv("AGYSUB_TEST_ALLOW_NOTIFY") != "1" {
		return ""
	}
	return strings.TrimSpace(m.HookEnv)
}

// notifyEnv loads the job's hook env file. When the job has no file, a process
// started with AGY_BOT and no env file on disk (notify.EnvHookFromProcess) uses
// WEBHOOK_URL, WEBHOOK_SECRET, and BOT from the environment. Ambient webhook
// variables without that marker are ignored so a test or a human shell that
// happens to export WEBHOOK_URL does not post.
func notifyEnv(hookEnvPath string) (notify.Env, bool, error) {
	if hookEnvPath != "" {
		env, err := notify.LoadEnv(hookEnvPath)
		if err != nil {
			return notify.Env{}, false, err
		}
		return env, true, nil
	}
	if testing.Testing() && os.Getenv("AGYSUB_TEST_ALLOW_NOTIFY") != "1" {
		return notify.Env{}, false, nil
	}
	if os.Getenv(notify.EnvHookFromProcess) != "1" {
		return notify.Env{}, false, nil
	}
	env := notify.EnvFromProcess()
	if strings.TrimSpace(env.WebhookURL) == "" {
		return notify.Env{}, false, nil
	}
	return env, true, nil
}

func resolveHost() string {
	if h := strings.TrimSpace(os.Getenv(hostEnvVar)); h != "" {
		return h
	}
	return defaultHost
}

func resolveConversationID(jobDir string, m jobstore.Meta, res *streamjson.Result) string {
	if res != nil && res.ConversationID != "" {
		return res.ConversationID
	}
	if prog, ok := jobstore.ReadProgressDir(jobDir); ok && prog.ConversationID != "" {
		return prog.ConversationID
	}
	return m.ConversationID
}

// buildDonePayload assembles the terminal webhook payload from job metadata,
// agy's decoded result (when present), and the resolved exit code.
func buildDonePayload(jobDir string, m jobstore.Meta, bot string, res *streamjson.Result, exitCode int, now time.Time) notify.DonePayload {
	event := notify.EventFailed
	if res != nil && res.Status == streamjson.StatusSuccess && exitCode == 0 {
		event = notify.EventDone
	}

	mode := m.Command
	if mode == "" {
		mode = defaultMode
	}

	convID := resolveConversationID(jobDir, m, res)

	var status string
	if res != nil && res.Status != "" {
		status = res.Status
	} else {
		switch exitCode {
		case jobstore.ExitTimeout:
			status = "TIMEOUT"
		case jobstore.ExitSIGINT, jobstore.ExitSIGTERM:
			status = "CANCELLED"
		default:
			status = streamjson.StatusError
		}
	}

	var durationS float64
	if res != nil && res.DurationSeconds > 0 {
		durationS = res.DurationSeconds
	} else if !m.StartedAt.IsZero() {
		if d := now.Sub(m.StartedAt).Seconds(); d > 0 {
			durationS = d
		}
	}

	var final string
	if res != nil {
		switch {
		case res.Response != "":
			final = notify.TruncateRunes(res.Response, notify.MaxFinalRunes)
		case len(res.StructuredOutput) > 0:
			final = notify.TruncateRunes(string(res.StructuredOutput), notify.MaxFinalRunes)
		case res.Error != "":
			final = notify.TruncateRunes(res.Error, notify.MaxFinalRunes)
		}
	}

	var usage *streamjson.Usage
	if res != nil {
		usage = res.Usage
	}

	return notify.DonePayload{
		Source:         notify.Source,
		Event:          event,
		Bot:            bot,
		JobID:          m.ID,
		Host:           resolveHost(),
		Mode:           mode,
		ConversationID: convID,
		Status:         status,
		ExitCode:       exitCode,
		DurationS:      durationS,
		Final:          final,
		Usage:          usage,
	}
}

// notifyDone posts the terminal done/failed webhook after result.json and
// exit_code have been written. A 2xx response records jobstore.NotifiedFile so
// a re-run never double-posts. Posting failures are logged to errW and never
// change the job outcome.
func notifyDone(jobDir string, m jobstore.Meta, res *streamjson.Result, exitCode int, errW io.Writer) {
	hookEnvPath := resolveHookEnv(m)
	notifiedPath := filepath.Join(jobDir, jobstore.NotifiedFile)
	if _, err := os.Stat(notifiedPath); err == nil {
		return
	}

	env, ok, err := notifyEnv(hookEnvPath)
	if err != nil {
		_, _ = fmt.Fprintf(errW, "\nagy-mcp: could not load hook env %q: %v\n", hookEnvPath, err)
		return
	}
	if !ok {
		return
	}

	payload := buildDonePayload(jobDir, m, env.Bot, res, exitCode, time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()

	if err := notify.Post(ctx, env, payload); err != nil {
		_, _ = fmt.Fprintf(errW, "\nagy-mcp: done webhook failed: %v\n", err)
		return
	}
	if err := writeNotified(jobDir); err != nil {
		_, _ = fmt.Fprintf(errW, "\nagy-mcp: could not write %s sentinel: %v\n", jobstore.NotifiedFile, err)
	}
}

// writeNotified atomically creates jobstore.NotifiedFile with owner-only 0600
// permissions so concurrent readers never observe a partial sentinel.
func writeNotified(jobDir string) error {
	f, err := os.CreateTemp(jobDir, jobstore.NotifiedFile+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := io.WriteString(f, time.Now().UTC().Format(time.RFC3339)+"\n"); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// Pin 0600 explicitly regardless of process umask, matching jobstore.writeFileAtomic.
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(jobDir, jobstore.NotifiedFile)); err != nil {
		return err
	}
	cleanup = false
	return nil
}
