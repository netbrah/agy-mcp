package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
)

// MaxSteerBytes caps one steer message. The hook prints every claimed message
// into a single injectSteps object on agy's stdout inside a 10 s hook budget, and
// the text stays in the conversation history for good, so a steer is a short
// course correction rather than a second prompt.
const MaxSteerBytes = 16 << 10

// maxSteerTargetBytes bounds a target conversation id. agy's conversation ids
// are UUIDs; the bound only stops a pathological value from being written into
// the inbox, it does not try to validate the id's shape.
const maxSteerTargetBytes = 256

// SteerClaimedDir is the inbox subdirectory steer.sh renames a message into when
// it delivers it. The rename is the claim: only the hook process whose rename
// succeeds injects the message, so concurrent hooks (a swarm's workers share the
// job's AGYBOT_JOB_DIR) never deliver one message twice.
const SteerClaimedDir = "claimed"

// steerFileExt is the suffix steer.sh's glob matches. Temp files written on the
// way to a rename carry a different suffix and a leading dot, so the hook can
// never claim a half-written message.
const steerFileExt = ".json"

// steerAfterWrite, when set, runs between the inbox write and the post-write
// state check. It is a test seam only: the job ending (or the hook claiming the
// message) inside that window cannot be timed from outside.
var steerAfterWrite func(path string)

// Errors Steer returns for a refused request, so callers (the MCP tool and the
// agy-sub CLI) can tell a bad request from an I/O failure.
var (
	ErrSteerEmpty    = errors.New("steer message is empty")
	ErrSteerTooLarge = fmt.Errorf("steer message exceeds %d bytes", MaxSteerBytes)
	ErrSteerTarget   = errors.New("steer target must be a conversation id without whitespace or control characters")
	ErrSteerFinished = errors.New("job is not running")
)

// steerMessage is one inbox file. steer.sh reads target and message, and logs
// id in the steer_delivered event; target is always written (even "") so the
// hook never has to guess what an absent key means.
type steerMessage struct {
	ID        string    `json:"id"`
	Message   string    `json:"message"`
	Target    string    `json:"target"`
	CreatedAt time.Time `json:"created_at"`
}

// Steer queues msg for a running job; the PreInvocation hook (internal/hookscripts/steer.sh)
// injects it before the agent's next model call. target "" = the job's root conversation,
// otherwise a conversation id (e.g. a swarm worker). Owned by piece "steer" (SPEC.md).
//
// A job that is not running (state from the same derivation agy_status uses) is
// refused with ErrSteerFinished: nothing would ever claim the message, and the
// caller should resume the conversation in a new job instead. A job that ends
// between that check and the write is caught by a second check after the write,
// which withdraws the message if the hook has not already claimed it.
func (m *Manager) Steer(id, msg, target string) (SteerAck, error) {
	if strings.TrimSpace(msg) == "" {
		return SteerAck{}, ErrSteerEmpty
	}
	if len(msg) > MaxSteerBytes {
		return SteerAck{}, ErrSteerTooLarge
	}
	target = strings.TrimSpace(target)
	if !validSteerTarget(target) {
		return SteerAck{}, ErrSteerTarget
	}
	state, err := m.State(id)
	if err != nil {
		return SteerAck{}, err
	}
	if state != StateRunning {
		return SteerAck{}, fmt.Errorf("%w: job %s is %s; start a new job that resumes its conversation instead", ErrSteerFinished, id, state)
	}
	dir, err := m.store.Dir(id)
	if err != nil {
		return SteerAck{}, err
	}
	inbox, err := ensureInbox(dir)
	if err != nil {
		return SteerAck{}, err
	}

	// newID's "<unixnano>-<random hex>" form is the file name contract in
	// SPEC.md: the decimal prefix makes the hook's glob order the send order
	// (19 digits until the year 2286), and the random part keeps two steers in the
	// same nanosecond apart.
	msgID, err := newID()
	if err != nil {
		return SteerAck{}, err
	}
	body, err := json.Marshal(steerMessage{ID: msgID, Message: msg, Target: target, CreatedAt: time.Now().UTC()})
	if err != nil {
		return SteerAck{}, err
	}
	path := filepath.Join(inbox, msgID+steerFileExt)
	if err := writeSteerFile(inbox, path, body); err != nil {
		return SteerAck{}, err
	}
	if steerAfterWrite != nil {
		steerAfterWrite(path)
	}

	// The job may have ended between the state check and the rename. Withdraw
	// the message then, so the caller learns it will never be delivered. If the
	// remove finds nothing the hook already claimed it, which means it was
	// delivered, so the steer stands.
	if st, err := m.State(id); err == nil && st != StateRunning {
		if rmErr := os.Remove(path); rmErr == nil {
			return SteerAck{}, fmt.Errorf("%w: job %s ended (%s) before the message could be delivered; start a new job that resumes its conversation instead", ErrSteerFinished, id, st)
		}
	}
	return SteerAck{JobID: id, MessageID: msgID, Target: target, Path: path}, nil
}

// SteerAck reports where a steer message was queued.
type SteerAck struct {
	JobID     string `json:"job_id"`
	MessageID string `json:"message_id"`
	Target    string `json:"target,omitempty"`
	Path      string `json:"path"`
}

// SteerState counts a job's steer messages: pending are queued in inbox/ and not
// yet claimed by the hook, delivered are those the hook renamed into
// inbox/claimed/ (and so injected). A job that was never steered has no inbox and
// reports zero for both. The job must exist.
func (m *Manager) SteerState(id string) (pending, delivered int, err error) {
	if _, err := m.store.Load(id); err != nil {
		return 0, 0, err
	}
	dir, err := m.store.Dir(id)
	if err != nil {
		return 0, 0, err
	}
	inbox := filepath.Join(dir, jobstore.InboxDir)
	if pending, err = countSteerFiles(inbox); err != nil {
		return 0, 0, err
	}
	if delivered, err = countSteerFiles(filepath.Join(inbox, SteerClaimedDir)); err != nil {
		return 0, 0, err
	}
	return pending, delivered, nil
}

// validSteerTarget accepts "" (the root conversation) or a single token with no
// whitespace or control characters. The hook compares it verbatim against the
// payload's conversationId, so a value with a newline or space could only ever
// fail to match; refusing it up front tells the caller instead of leaving a
// message that sits pending forever.
func validSteerTarget(target string) bool {
	if len(target) > maxSteerTargetBytes || !utf8.ValidString(target) {
		return false
	}
	return !strings.ContainsFunc(target, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

// ensureInbox creates <jobDir>/inbox owner-only (AGENTS.md: every directory
// under the state root is 0700) and refuses one that is not a real directory, so
// a symlink planted in the job dir cannot redirect where messages are written.
func ensureInbox(jobDir string) (string, error) {
	inbox := filepath.Join(jobDir, jobstore.InboxDir)
	if err := os.Mkdir(inbox, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("create steer inbox: %w", err)
	}
	fi, err := os.Lstat(inbox)
	if err != nil {
		return "", fmt.Errorf("stat steer inbox: %w", err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("steer inbox %s is not a directory", inbox)
	}
	return inbox, nil
}

// writeSteerFile publishes body at path via a temp file and a rename, so the
// hook never reads a partial message. The temp name starts with a dot and does
// not end in .json, so steer.sh's "*.json" glob cannot pick it up. 0600 because
// the message is prompt text for the agent.
func writeSteerFile(inbox, path string, body []byte) error {
	tmp, err := os.CreateTemp(inbox, ".steer-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	// CreateTemp's 0600 still passes through the umask; pin it outright, as
	// jobstore's writeFileAtomic does.
	if err := os.Chmod(tmpName, 0o600); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// countSteerFiles counts the message files directly in dir, matching what the
// hook's glob would see: regular files ending in .json, not dot-prefixed temp
// files or subdirectories. A missing dir counts as zero.
func countSteerFiles(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if e.Type().IsRegular() && strings.HasSuffix(name, steerFileExt) && !strings.HasPrefix(name, ".") {
			n++
		}
	}
	return n, nil
}
