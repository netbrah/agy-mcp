package manager

import (
	"fmt"
	"os"
	"path/filepath"
)

// Slash-command modes accepted by StartRequest.Command (SPEC.md).
// An empty Command is a plain run whose prompt is sent literally with
// --disable-slash-commands. Any non-empty value enables agy's slash-command
// expansion and prefixes the prompt with "/<command> ".
//
// goal sends "/goal <prompt>": agy keeps working until it has verified the
// objective complete (D/commands/goal.md); it needs no interview, so SkipInterview
// stays false by default.
//
// For teamwork, callers default SkipInterview to true (the tool layer sets it
// because headless runs cannot answer interactive interview questions); the
// manager simply honours StartRequest.SkipInterview as supplied.
const (
	CommandSwarm       = "swarm"
	CommandBoost       = "boost"
	CommandTeamwork    = "teamwork"
	CommandGoal        = "goal"
	CommandRunWorkflow = "run-workflow"

	// skipInterviewParam is the Request Parameter agy defines for slash-command
	// runs that should proceed without an interactive interview (SPEC.md).
	skipInterviewParam = "[skip-interview]"
)

// validateCommand checks that cmd is empty (plain run) or one of the supported
// agy slash commands.
func validateCommand(cmd string) error {
	switch cmd {
	case "", CommandSwarm, CommandBoost, CommandTeamwork, CommandGoal, CommandRunWorkflow:
		return nil
	default:
		return fmt.Errorf("unsupported command %q: must be empty or one of %s, %s, %s, %s, %s",
			cmd, CommandSwarm, CommandBoost, CommandTeamwork, CommandGoal, CommandRunWorkflow)
	}
}

// effectivePrompt returns the prompt string passed to agy's -p flag.
//
// Plain runs (Command == "") send req.Prompt unchanged. Slash-command runs
// (Command != "") prefix the prompt with "/<command> ", inserting
// "[skip-interview] " after the command when req.SkipInterview is true.
// goal sends "/goal <prompt>": agy keeps working until it has verified the
// objective complete (D/commands/goal.md); it needs no interview, so SkipInterview
// stays false by default.
//
// For teamwork, callers default SkipInterview to true (the tool layer sets it);
// the manager honours the field as supplied without overriding it.
func effectivePrompt(req StartRequest) string {
	if req.Command == "" {
		return req.Prompt
	}
	if req.SkipInterview {
		return "/" + req.Command + " " + skipInterviewParam + " " + req.Prompt
	}
	return "/" + req.Command + " " + req.Prompt
}

// validateHookEnv checks that path, when non-empty, is an absolute path to a
// readable regular file. On POSIX the file must be mode 600 so a webhook
// secret is not group- or world-readable. Empty path means no per-job hook
// env file.
func validateHookEnv(path string) error {
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("hook_env %q must be an absolute path", path)
	}
	// Stat before Open so a FIFO or special device is rejected without blocking.
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("hook_env %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("hook_env %q must be a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("hook_env %q is not readable: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	// Re-stat the open descriptor to close the window between Stat and Open.
	finfo, err := f.Stat()
	if err != nil {
		return fmt.Errorf("hook_env %q: %w", path, err)
	}
	if !finfo.Mode().IsRegular() {
		return fmt.Errorf("hook_env %q must be a regular file", path)
	}
	if err := rejectLooseHookEnv(finfo); err != nil {
		return fmt.Errorf("hook_env %q %w", path, err)
	}
	return nil
}
