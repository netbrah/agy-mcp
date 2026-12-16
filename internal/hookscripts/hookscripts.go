// Package hookscripts embeds the agy hook scripts the installer writes (SPEC.md).
// notify.sh is owned by piece "notify", steer.sh by piece "steer", this file by "surface".
package hookscripts

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed notify.sh
var Notify []byte

//go:embed steer.sh
var Steer []byte

// Hook script names, hooks.json top-level group keys, and command timeouts
// installed by agy-sub install-hooks (SPEC.md).
const (
	NotifyScriptName = "notify.sh"
	SteerScriptName  = "steer.sh"
	NotifyHookKey    = "agy-sub-notify"
	SteerHookKey     = "agy-sub-steer"
	NotifyTimeout    = 15
	SteerTimeout     = 10
)

// InstallOptions configures hook script installation and hooks.json merging.
type InstallOptions struct {
	Bot       string
	HooksFile string // path to hooks.json; if empty uses DefaultPaths()
	Dir       string // path to scripts/env dir; if empty uses DefaultPaths()
	DryRun    bool
}

// InstallResult reports the paths touched (or planned, under DryRun) by Install.
type InstallResult struct {
	HooksFile       string   `json:"hooks_file"`
	Dir             string   `json:"dir"`
	ScriptsWritten  []string `json:"scripts_written,omitempty"`
	BackupFile      string   `json:"backup_file,omitempty"`
	EnvFile         string   `json:"env_file,omitempty"`
	EnvCreated      bool     `json:"env_created,omitempty"`
	DryRun          bool     `json:"dry_run,omitempty"`
	MergedHooksJSON string   `json:"-"`
}

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

type notifyHookGroup struct {
	Stop []hookCommand `json:"Stop"`
}

type steerHookGroup struct {
	PreInvocation []hookCommand `json:"PreInvocation"`
}

// DefaultPaths returns the default agy hooks.json path and agy-bot-hook
// scripts/env directory under the current user's home directory.
func DefaultPaths() (hooksFile, dir string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".gemini", "config", "hooks.json"),
		filepath.Join(home, ".config", "agy-bot-hook"),
		nil
}

// Install writes the embedded notify.sh and steer.sh hook scripts, merges the
// agy-sub-notify and agy-sub-steer entries into hooks.json while preserving
// unrelated top-level entries, and optionally creates a per-bot env skeleton.
func Install(opts InstallOptions) (*InstallResult, error) {
	if opts.Bot != "" {
		if err := validateBotName(opts.Bot); err != nil {
			return nil, err
		}
	}

	hooksFile, dir, err := resolvePaths(opts.HooksFile, opts.Dir)
	if err != nil {
		return nil, err
	}

	existingBytes, existingPerm, existed, err := readExistingHooks(hooksFile)
	if err != nil {
		return nil, err
	}

	notifyPath := filepath.Join(dir, NotifyScriptName)
	steerPath := filepath.Join(dir, SteerScriptName)

	mergedBytes, err := mergeHooksJSON(existingBytes, notifyPath, steerPath)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", hooksFile, err)
	}

	res := &InstallResult{
		HooksFile:       hooksFile,
		Dir:             dir,
		DryRun:          opts.DryRun,
		MergedHooksJSON: string(mergedBytes),
	}
	if opts.Bot != "" {
		res.EnvFile = filepath.Join(dir, opts.Bot+".env")
	}

	if opts.DryRun {
		return res, nil
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create scripts directory %s: %w", dir, err)
	}

	if err := writeFileAtomic(notifyPath, Notify, 0o755); err != nil {
		return nil, fmt.Errorf("write %s: %w", notifyPath, err)
	}
	if err := writeFileAtomic(steerPath, Steer, 0o755); err != nil {
		return nil, fmt.Errorf("write %s: %w", steerPath, err)
	}
	res.ScriptsWritten = []string{notifyPath, steerPath}

	hooksDir := filepath.Dir(hooksFile)
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		return nil, fmt.Errorf("create hooks directory %s: %w", hooksDir, err)
	}

	// Back up hooks.json only when the merge changes it, so re-running
	// install-hooks on an already installed machine leaves no new files.
	if existed && !bytes.Equal(bytes.TrimSpace(existingBytes), bytes.TrimSpace(mergedBytes)) {
		backupPath := fmt.Sprintf("%s.bak-%s", hooksFile, time.Now().UTC().Format("20060102-150405.000000000"))
		if err := writeFileAtomic(backupPath, existingBytes, 0o600); err != nil {
			return nil, fmt.Errorf("write hooks backup %s: %w", backupPath, err)
		}
		res.BackupFile = backupPath
	}

	hooksPerm := fs.FileMode(0o600)
	if existed {
		hooksPerm = existingPerm
	}
	if err := writeFileAtomic(hooksFile, mergedBytes, hooksPerm); err != nil {
		return nil, fmt.Errorf("write hooks file %s: %w", hooksFile, err)
	}

	if opts.Bot != "" {
		created, err := ensureEnvFile(res.EnvFile, opts.Bot)
		if err != nil {
			return nil, err
		}
		res.EnvCreated = created
	}

	return res, nil
}

func resolvePaths(hooksFile, dir string) (string, string, error) {
	if hooksFile == "" || dir == "" {
		defHooks, defDir, err := DefaultPaths()
		if err != nil {
			return "", "", err
		}
		if hooksFile == "" {
			hooksFile = defHooks
		}
		if dir == "" {
			dir = defDir
		}
	}

	var err error
	hooksFile, err = expandTilde(hooksFile)
	if err != nil {
		return "", "", err
	}
	dir, err = expandTilde(dir)
	if err != nil {
		return "", "", err
	}
	return filepath.Clean(hooksFile), filepath.Clean(dir), nil
}

func expandTilde(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("expand home directory in %q: %w", p, err)
	}
	if p == "~" {
		return home, nil
	}
	return filepath.Join(home, p[2:]), nil
}

// validateBotName ensures bot is a safe single filename component so joining
// "<bot>.env" inside the hook directory cannot traverse paths or inject
// special characters into the generated env file.
func validateBotName(name string) error {
	if name == "." || name == ".." || strings.Contains(name, "..") {
		return fmt.Errorf("invalid bot name %q: must not be '.' or contain '..'", name)
	}
	for i := range len(name) {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("invalid bot name %q: only [A-Za-z0-9._-] characters are allowed", name)
		}
	}
	return nil
}

func readExistingHooks(path string) (data []byte, perm fs.FileMode, existed bool, err error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, false, nil
		}
		return nil, 0, false, fmt.Errorf("stat %s: %w", path, err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		return nil, 0, false, fmt.Errorf("read %s: %w", path, err)
	}
	return data, info.Mode().Perm(), true, nil
}

func mergeHooksJSON(existing []byte, notifyPath, steerPath string) ([]byte, error) {
	entries := make(map[string]json.RawMessage)
	trimmed := bytes.TrimSpace(existing)
	if len(trimmed) > 0 {
		// Reject valid non-object JSON values such as null, arrays, or scalars.
		if trimmed[0] != '{' {
			return nil, errors.New("hooks file must contain a JSON object")
		}
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return nil, err
		}
		if entries == nil {
			return nil, errors.New("hooks file must contain a JSON object")
		}
	}

	notifyRaw, err := json.Marshal(notifyHookGroup{
		Stop: []hookCommand{{
			Type:    "command",
			Command: notifyPath,
			Timeout: NotifyTimeout,
		}},
	})
	if err != nil {
		return nil, err
	}

	steerRaw, err := json.Marshal(steerHookGroup{
		PreInvocation: []hookCommand{{
			Type:    "command",
			Command: steerPath,
			Timeout: SteerTimeout,
		}},
	})
	if err != nil {
		return nil, err
	}

	entries[NotifyHookKey] = notifyRaw
	entries[SteerHookKey] = steerRaw

	out, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// writeFileAtomic writes data to a temporary file in the target's directory,
// sets exact permissions (ignoring umask), and renames it into place so
// readers never see a partially written script or hooks.json.
func writeFileAtomic(path string, data []byte, perm fs.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".agy-sub-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// ensureEnvFile creates the per-bot env skeleton exclusively with 0600 perms.
// An existing file is never overwritten or read so configured secrets stay untouched.
func ensureEnvFile(path, bot string) (bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, fmt.Errorf("create env file %s: %w", path, err)
	}

	content := fmt.Sprintf("WEBHOOK_URL=\nWEBHOOK_SECRET=\nBOT=%s\n", bot)
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return false, fmt.Errorf("write env file %s: %w", path, err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return false, fmt.Errorf("chmod env file %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return false, fmt.Errorf("close env file %s: %w", path, err)
	}
	return true, nil
}
