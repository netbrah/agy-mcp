// Command agy-sub is the CLI twin of the fork's subagent MCP tools (SPEC.md).
// It outputs JSON on stdout for all subcommands (and {"error": "..."} with
// exit code 1 on errors), except run-job which delegates directly to the
// detached supervisor process exactly like agy-mcp run-job.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"runtime"

	"github.com/tphakala/agy-mcp/v2/internal/config"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
	"github.com/tphakala/agy-mcp/v2/internal/notify"
	"github.com/tphakala/agy-mcp/v2/internal/supervisor"
)

// deps groups runtime dependencies so tests can inject configuration or a
// custom manager without touching global state or real user home directories.
type deps struct {
	resolveConfig func() (config.Config, error)
	newManager    func(config.Config) *manager.Manager
	localHost     func() string
	getenv        func(string) string
}

func defaultDeps() deps {
	return deps{
		resolveConfig: resolveSubConfig,
		newManager:    manager.New,
		localHost:     detectLocalHost,
		getenv:        os.Getenv,
	}
}

// resolveSubConfig loads runtime configuration and pins SupervisorExe to this
// binary's own executable path so agy-sub is self-contained (for example on a
// Mac where only the agy-sub binary is installed).
func resolveSubConfig() (config.Config, error) {
	cfg, err := config.Resolve()
	if err != nil {
		return config.Config{}, err
	}
	self, err := os.Executable()
	if err != nil {
		return config.Config{}, fmt.Errorf("resolve own executable: %w", err)
	}
	cfg.SupervisorExe = self
	return cfg, nil
}

func detectLocalHost() string {
	if runtime.GOOS == "darwin" {
		return hostMac
	}
	return hostBot
}

func main() {
	// Keep stdout clean for JSON output (and keep run-job logs on stderr).
	log.SetOutput(os.Stderr)
	log.SetPrefix("agy-sub: ")

	if err := notify.ApplyProcessIdentity(); err != nil {
		fmt.Fprintf(os.Stderr, "agy-sub: %v\n", err)
		os.Exit(1)
	}

	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, defaultDeps()))
}

type errorOutput struct {
	Error string `json:"error"`
}

func writeJSON(w io.Writer, v any) int {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		// Best-effort fallback if marshalling fails.
		_, _ = fmt.Fprintf(w, "{\"error\":%q}\n", err.Error())
		return 1
	}
	return 0
}

func writeError(w io.Writer, err error) int {
	enc := json.NewEncoder(w)
	_ = enc.Encode(errorOutput{Error: err.Error()})
	return 1
}

// run dispatches one agy-sub invocation and returns its process exit code.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, d deps) int {
	if len(args) == 0 {
		return writeError(stdout, fmt.Errorf("missing subcommand: want start, check, steer, stop, usage, list, install-hooks, or run-job"))
	}

	sub := args[0]
	rest := args[1:]

	// run-job delegates directly to the supervisor with plain stderr diagnostics,
	// matching agy-mcp run-job so StartJob's detached supervisor contract is identical.
	if sub == "run-job" {
		return runJob(rest, stderr)
	}

	var (
		out any
		err error
	)

	switch sub {
	case "start":
		out, err = cmdStart(ctx, rest, stdin, d)
	case "check":
		out, err = cmdCheck(rest, d)
	case "steer":
		out, err = cmdSteer(rest, stdin, d)
	case "stop":
		out, err = cmdStop(rest, d)
	case "usage":
		out, err = cmdUsage(ctx, rest, d)
	case "list":
		out, err = cmdList(ctx, rest, d)
	case "install-hooks":
		return cmdInstallHooks(rest, stdout)
	default:
		return writeError(stdout, fmt.Errorf("unknown subcommand %q: want start, check, steer, stop, usage, list, install-hooks, or run-job", sub))
	}

	if err != nil {
		return writeError(stdout, err)
	}
	return writeJSON(stdout, out)
}

func runJob(args []string, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, "usage: agy-sub run-job <jobDir>")
		return 2
	}
	if err := manager.VerifyJobDir(args[0]); err != nil {
		_, _ = fmt.Fprintf(stderr, "run-job: %v\n", err)
		return 1
	}
	if err := supervisor.Run(args[0]); err != nil {
		_, _ = fmt.Fprintf(stderr, "run-job: %v\n", err)
		return 1
	}
	return 0
}
