package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tphakala/agy-mcp/v2/internal/config"
	"github.com/tphakala/agy-mcp/v2/internal/hookscripts"
	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
	"github.com/tphakala/agy-mcp/v2/internal/streamjson"
)

const (
	hostBot    = "bot"
	hostMac    = "mac"
	hostRemote = "remote"

	modePlain    = "plain"
	modeBoost    = "boost"
	modeSwarm    = "swarm"
	modeTeamwork = "teamwork"
	modeGoal     = "goal"
	modeWorkflow = "workflow"

	cmdRunWorkflow = "run-workflow"

	envHookEnv = "AGY_BOT_HOOK_ENV"

	poolClaudeGPT = "Claude and GPT models"
	poolGemini    = "Gemini Models"

	maxCheckEvents = 10
)

var validEfforts = []string{"low", "medium", "high", "xhigh"}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	// Discard default flag usage output so stdout stays clean JSON errors.
	fs.SetOutput(io.Discard)
	return fs
}

func modeToCommand(mode string) (string, error) {
	switch mode {
	case "", modePlain:
		return "", nil
	case modeBoost, modeSwarm, modeTeamwork, modeGoal:
		return mode, nil
	case modeWorkflow:
		return cmdRunWorkflow, nil
	default:
		return "", fmt.Errorf("invalid mode %q: want plain, boost, swarm, teamwork, goal, or workflow", mode)
	}
}

func commandToMode(cmd string) string {
	switch cmd {
	case "":
		return modePlain
	case cmdRunWorkflow:
		return modeWorkflow
	default:
		return cmd
	}
}

func validateHost(host string) (string, error) {
	switch host {
	case "", hostBot:
		return hostBot, nil
	case hostMac:
		return hostMac, nil
	case hostRemote:
		return "", errors.New(`host "remote" is not implemented`)
	default:
		return "", fmt.Errorf("invalid host %q: want bot, mac, or remote", host)
	}
}

func parsePositiveTimeout(raw string) (time.Duration, error) {
	var d time.Duration
	if secs, err := strconv.Atoi(raw); err == nil {
		d = time.Duration(secs) * time.Second
	} else {
		parsed, perr := time.ParseDuration(raw)
		if perr != nil {
			return 0, fmt.Errorf("invalid timeout %q: %w", raw, perr)
		}
		d = parsed
	}
	if d <= 0 {
		return 0, fmt.Errorf("invalid timeout %q: want a positive duration like 2h or 30m", raw)
	}
	if d > manager.MaxJobTimeout {
		return 0, fmt.Errorf("timeout %q exceeds maximum of %s", raw, manager.MaxJobTimeout)
	}
	return d, nil
}

func resolveManager(d deps, ensureStateDir bool) (config.Config, *manager.Manager, error) {
	cfg, err := d.resolveConfig()
	if err != nil {
		return config.Config{}, nil, fmt.Errorf("config: %w", err)
	}
	if ensureStateDir {
		if err := manager.EnsurePrivateStateDir(cfg.StateDir); err != nil {
			return config.Config{}, nil, fmt.Errorf("state dir: %w", err)
		}
	} else {
		if err := manager.VerifyStateDir(cfg.StateDir); err != nil {
			return config.Config{}, nil, fmt.Errorf("state dir: %w", err)
		}
	}
	return cfg, d.newManager(cfg), nil
}

// --- start ---

type startOutput struct {
	JobID          string `json:"job_id"`
	ConversationID string `json:"conversation_id,omitempty"`
	State          string `json:"state"`
	Host           string `json:"host"`
	Mode           string `json:"mode"`
}

type parsedStart struct {
	req    manager.StartRequest
	host   string
	mode   string
	resume string
}

func parseStartArgs(args []string, stdin io.Reader, getenv func(string) string) (parsedStart, error) {
	fs := newFlagSet("start")
	hostFlag := fs.String("host", hostBot, "target host (bot|mac|remote)")
	modeFlag := fs.String("mode", modePlain, "run mode (plain|boost|swarm|teamwork|goal|workflow)")
	cwdFlag := fs.String("cwd", "", "working directory")
	modelFlag := fs.String("model", "", "agy model id")
	effortFlag := fs.String("effort", "", "reasoning effort (low|medium|high|xhigh)")
	hookEnvFlag := fs.String("hook-env", getenv(envHookEnv), "path to per-bot hook env file")
	resumeFlag := fs.String("resume", "", "job id or conversation id to resume")
	skipInterviewFlag := fs.Bool("skip-interview", false, "prefix prompt with [skip-interview] (defaults to true for teamwork)")
	timeoutFlag := fs.String("timeout", "", "max wall-clock duration (e.g. 2h, 30m)")
	jsonSchemaFlag := fs.String("json-schema", "", "JSON schema string or file path")
	priorityFlag := fs.String("priority", "", "normal or optional")
	agentFlag := fs.String("agent", "", "agy agent name")
	sandboxFlag := fs.Bool("sandbox", false, "run agy with terminal restrictions")
	isolatedFlag := fs.Bool("isolated", false, "run agy in a fresh empty directory")
	disableMemoryFlag := fs.Bool("disable-memory", true, "pass --disable-memory to agy")

	if err := fs.Parse(args); err != nil {
		return parsedStart{}, err
	}

	host, err := validateHost(*hostFlag)
	if err != nil {
		return parsedStart{}, err
	}

	mode := *modeFlag
	if mode == "" {
		mode = modePlain
	}
	command, err := modeToCommand(mode)
	if err != nil {
		return parsedStart{}, err
	}

	if *effortFlag != "" && !slices.Contains(validEfforts, *effortFlag) {
		return parsedStart{}, fmt.Errorf("invalid effort %q: want one of %s", *effortFlag, strings.Join(validEfforts, ", "))
	}

	if *priorityFlag != "" && *priorityFlag != manager.PriorityNormal && *priorityFlag != manager.PriorityOptional {
		return parsedStart{}, fmt.Errorf("invalid priority %q: want %s or %s", *priorityFlag, manager.PriorityNormal, manager.PriorityOptional)
	}

	var timeout time.Duration
	if *timeoutFlag != "" {
		timeout, err = parsePositiveTimeout(*timeoutFlag)
		if err != nil {
			return parsedStart{}, err
		}
	}

	// Detect explicit --skip-interview so teamwork defaults to true while
	// --skip-interview=false still opts out.
	skipInterviewSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "skip-interview" {
			skipInterviewSet = true
		}
	})
	skipInterview := *skipInterviewFlag
	if !skipInterviewSet {
		skipInterview = mode == modeTeamwork
	}

	if fs.NArg() == 0 {
		return parsedStart{}, errors.New("missing prompt: pass PROMPT or - to read from stdin")
	}
	if fs.NArg() > 1 {
		return parsedStart{}, fmt.Errorf("unexpected extra argument %q (flags must precede PROMPT)", fs.Arg(1))
	}

	prompt := fs.Arg(0)
	if prompt == "-" {
		raw, rerr := io.ReadAll(stdin)
		if rerr != nil {
			return parsedStart{}, fmt.Errorf("read prompt from stdin: %w", rerr)
		}
		prompt = string(raw)
	}
	if strings.TrimSpace(prompt) == "" {
		return parsedStart{}, errors.New("prompt must not be empty")
	}

	return parsedStart{
		req: manager.StartRequest{
			Prompt:        prompt,
			Model:         *modelFlag,
			Effort:        *effortFlag,
			Agent:         *agentFlag,
			Sandbox:       *sandboxFlag,
			Isolated:      *isolatedFlag,
			JSONSchema:    *jsonSchemaFlag,
			Priority:      *priorityFlag,
			Cwd:           *cwdFlag,
			Timeout:       timeout,
			Command:       command,
			SkipInterview: skipInterview,
			HookEnv:       *hookEnvFlag,
			DisableMemory: *disableMemoryFlag,
		},
		host:   host,
		mode:   mode,
		resume: *resumeFlag,
	}, nil
}

func cmdStart(ctx context.Context, args []string, stdin io.Reader, d deps) (startOutput, error) {
	parsed, err := parseStartArgs(args, stdin, d.getenv)
	if err != nil {
		return startOutput{}, err
	}

	_, mgr, err := resolveManager(d, true)
	if err != nil {
		return startOutput{}, err
	}

	if parsed.resume != "" {
		convID, rerr := resolveResumeID(mgr, parsed.resume)
		if rerr != nil {
			return startOutput{}, rerr
		}
		parsed.req.ConversationID = convID
	}

	job, err := mgr.StartJob(parsed.req)
	if err != nil {
		return startOutput{}, err
	}
	resolvedConvID := mgr.AwaitConversationID(ctx, job)
	return startOutput{
		JobID:          job.ID,
		ConversationID: resolvedConvID,
		State:          job.State,
		Host:           parsed.host,
		Mode:           parsed.mode,
	}, nil
}

// resolveResumeID treats id as a job id when it exists in the job store and
// resolves it to that job's conversation_id; otherwise it passes id through as
// a raw agy conversation id.
func resolveResumeID(mgr *manager.Manager, id string) (string, error) {
	st, err := mgr.Status(id)
	if err == nil {
		if st.ConversationID == "" {
			return "", fmt.Errorf("job %q has no conversation_id to resume", id)
		}
		return st.ConversationID, nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, jobstore.ErrInvalidID) {
		return id, nil
	}
	return "", fmt.Errorf("resolve resume %q: %w", id, err)
}

// --- check ---

type checkOutput struct {
	JobID          string            `json:"job_id"`
	State          string            `json:"state"`
	Host           string            `json:"host"`
	Mode           string            `json:"mode"`
	ConversationID string            `json:"conversation_id,omitempty"`
	Model          string            `json:"model,omitempty"`
	Elapsed        string            `json:"elapsed"`
	StepType       string            `json:"step_type,omitempty"`
	Events         []json.RawMessage `json:"events"`
	PendingSteers  int               `json:"pending_steers"`
	Result         string            `json:"result,omitempty"`
	Partial        bool              `json:"partial,omitempty"`
	Error          string            `json:"error,omitempty"`
	FailureReason  string            `json:"failure_reason,omitempty"`
	Retryable      *bool             `json:"retryable,omitempty"`
	ErrorID        string            `json:"error_id,omitempty"`
	NumTurns       int               `json:"num_turns,omitempty"`
	Usage          *streamjson.Usage `json:"usage,omitempty"`
}

func cmdCheck(args []string, d deps) (checkOutput, error) {
	fs := newFlagSet("check")
	if err := fs.Parse(args); err != nil {
		return checkOutput{}, err
	}
	if fs.NArg() != 1 {
		return checkOutput{}, errors.New("usage: agy-sub check <job_id>")
	}
	jobID := fs.Arg(0)

	cfg, mgr, err := resolveManager(d, false)
	if err != nil {
		return checkOutput{}, err
	}

	st, err := mgr.Status(jobID)
	if err != nil {
		return checkOutput{}, err
	}

	store := jobstore.New(cfg.StateDir)
	meta, err := store.Load(jobID)
	if err != nil {
		return checkOutput{}, err
	}
	dir, err := store.Dir(jobID)
	if err != nil {
		return checkOutput{}, err
	}

	events, err := readLastEvents(filepath.Join(dir, jobstore.EventsFile), maxCheckEvents)
	if err != nil {
		return checkOutput{}, fmt.Errorf("read events: %w", err)
	}
	pending, err := countPendingSteers(filepath.Join(dir, jobstore.InboxDir))
	if err != nil {
		return checkOutput{}, fmt.Errorf("count pending steers: %w", err)
	}

	return checkOutput{
		JobID:          jobID,
		State:          st.State,
		Host:           d.localHost(),
		Mode:           commandToMode(meta.Command),
		ConversationID: st.ConversationID,
		Model:          st.Model,
		Elapsed:        st.Elapsed.Round(time.Second).String(),
		StepType:       st.StepType,
		Events:         events,
		PendingSteers:  pending,
		Result:         st.Result,
		Partial:        st.Partial,
		Error:          st.Error,
		FailureReason:  st.FailureReason,
		Retryable:      st.Retryable,
		ErrorID:        st.ErrorID,
		NumTurns:       st.NumTurns,
		Usage:          st.Usage,
	}, nil
}

// readLastEvents returns up to limit non-empty lines from the tail of path.
// Valid JSON lines are kept as raw JSON objects; non-JSON lines are encoded as
// JSON strings so output serialization cannot fail on a partial hook write.
func readLastEvents(path string, limit int) ([]json.RawMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []json.RawMessage{}, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	ring := make([]json.RawMessage, 0, limit)
	sc := bufio.NewScanner(f)
	// Allow lines up to 1 MiB in case a hook event carries a long summary.
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var item json.RawMessage
		if json.Valid(line) {
			item = bytes.Clone(line)
		} else {
			encoded, merr := json.Marshal(string(line))
			if merr != nil {
				return nil, merr
			}
			item = encoded
		}
		if len(ring) < limit {
			ring = append(ring, item)
		} else {
			copy(ring, ring[1:])
			ring[limit-1] = item
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return ring, nil
}

// countPendingSteers counts regular .json files directly inside inboxDir,
// ignoring subdirectories such as claimed/.
func countPendingSteers(inboxDir string) (int, error) {
	entries, err := os.ReadDir(inboxDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	count := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if e.Type().IsRegular() {
			count++
			continue
		}
		// Some filesystems leave d_type unknown (0); fall back to stat.
		if e.Type() == 0 {
			if info, ierr := e.Info(); ierr == nil && info.Mode().IsRegular() {
				count++
			}
		}
	}
	return count, nil
}

// --- steer ---

func cmdSteer(args []string, stdin io.Reader, d deps) (manager.SteerAck, error) {
	// Support both `steer <JOB> [--target CONV] <MSG>` and `steer [--target CONV] <JOB> <MSG>`.
	fs1 := newFlagSet("steer")
	target := fs1.String("target", "", "target conversation id (omit for leader)")
	if err := fs1.Parse(args); err != nil {
		return manager.SteerAck{}, err
	}
	if fs1.NArg() == 0 {
		return manager.SteerAck{}, errors.New("usage: agy-sub steer <job_id> [--target <conv_id>] <message|->")
	}

	jobID := fs1.Arg(0)
	rest := fs1.Args()[1:]

	fs2 := newFlagSet("steer")
	target2 := fs2.String("target", *target, "target conversation id (omit for leader)")
	if err := fs2.Parse(rest); err != nil {
		return manager.SteerAck{}, err
	}
	if fs2.NArg() != 1 {
		return manager.SteerAck{}, errors.New("usage: agy-sub steer <job_id> [--target <conv_id>] <message|->")
	}

	msg := fs2.Arg(0)
	if msg == "-" {
		raw, err := io.ReadAll(stdin)
		if err != nil {
			return manager.SteerAck{}, fmt.Errorf("read message from stdin: %w", err)
		}
		msg = string(raw)
	}
	if strings.TrimSpace(msg) == "" {
		return manager.SteerAck{}, errors.New("steer message must not be empty")
	}

	_, mgr, err := resolveManager(d, false)
	if err != nil {
		return manager.SteerAck{}, err
	}
	return mgr.Steer(jobID, msg, *target2)
}

// --- stop ---

type stopOneOutput struct {
	JobID string `json:"job_id"`
	State string `json:"state"`
}

type stopAllOutput struct {
	Stopped []stopOneOutput `json:"stopped"`
	Count   int             `json:"count"`
}

func cmdStop(args []string, d deps) (any, error) {
	fs := newFlagSet("stop")
	allFlag := fs.Bool("all", false, "stop every running job")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	if *allFlag && fs.NArg() > 0 {
		return nil, errors.New("cannot specify both a job_id and --all")
	}
	if !*allFlag && fs.NArg() == 0 {
		return nil, errors.New("usage: agy-sub stop <job_id> | --all")
	}
	if !*allFlag && fs.NArg() > 1 {
		return nil, fmt.Errorf("unexpected extra argument %q", fs.Arg(1))
	}

	cfg, mgr, err := resolveManager(d, false)
	if err != nil {
		return nil, err
	}

	if !*allFlag {
		jobID := fs.Arg(0)
		return stopOne(mgr, jobID)
	}

	store := jobstore.New(cfg.StateDir)
	ids, err := store.List()
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}

	stopped := make([]stopOneOutput, 0)
	var errs []error
	for _, id := range ids {
		st, serr := mgr.State(id)
		if serr != nil || st != manager.StateRunning {
			continue
		}
		res, cerr := stopOne(mgr, id)
		if cerr != nil {
			errs = append(errs, fmt.Errorf("stop %s: %w", id, cerr))
			continue
		}
		stopped = append(stopped, res)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return stopAllOutput{Stopped: stopped, Count: len(stopped)}, nil
}

func stopOne(mgr *manager.Manager, jobID string) (stopOneOutput, error) {
	if err := mgr.Cancel(jobID); err != nil {
		return stopOneOutput{}, err
	}
	state := "unknown"
	if s, err := mgr.State(jobID); err == nil {
		state = s
	}
	// Mark dismissed best-effort, mirroring agy_cancel.
	_ = mgr.MarkDismissed(jobID)
	return stopOneOutput{JobID: jobID, State: state}, nil
}

// --- usage ---

type usageBucketOutput struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Window            string  `json:"window"`
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetTime         string  `json:"reset_time,omitempty"`
	Refilled          bool    `json:"refilled"`
}

type usageGroupOutput struct {
	Name             string              `json:"name"`
	Level            string              `json:"level"`
	RemainingPercent int                 `json:"remaining_percent"`
	Window           string              `json:"window"`
	ResetTime        string              `json:"reset_time,omitempty"`
	Description      string              `json:"description,omitempty"`
	Buckets          []usageBucketOutput `json:"buckets"`
}

type usageOutput struct {
	CheckedAt string             `json:"checked_at"`
	Groups    []usageGroupOutput `json:"groups"`
}

func formatQuotaTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func cmdUsage(ctx context.Context, args []string, d deps) (usageOutput, error) {
	fs := newFlagSet("usage")
	maxAgeFlag := fs.String("max-age", "", "max cached reading age (Go duration, e.g. 60s)")
	if err := fs.Parse(args); err != nil {
		return usageOutput{}, err
	}
	if fs.NArg() > 0 {
		return usageOutput{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	var maxAge time.Duration
	if *maxAgeFlag != "" {
		parsed, err := time.ParseDuration(*maxAgeFlag)
		if err != nil {
			return usageOutput{}, fmt.Errorf("invalid max-age %q: %w", *maxAgeFlag, err)
		}
		if parsed <= 0 {
			return usageOutput{}, fmt.Errorf("invalid max-age %q: want a positive duration", *maxAgeFlag)
		}
		maxAge = parsed
	}

	_, mgr, err := resolveManager(d, false)
	if err != nil {
		return usageOutput{}, err
	}

	snap, err := mgr.Usage(ctx, maxAge)
	if err != nil {
		return usageOutput{}, err
	}
	levels := mgr.QuotaLevels(snap)
	out := usageOutput{
		CheckedAt: formatQuotaTime(snap.CheckedAt),
		Groups:    make([]usageGroupOutput, 0, len(levels)),
	}
	for i := range levels {
		gq := &levels[i]
		g := usageGroupOutput{
			Name:             gq.Group.Name,
			Level:            string(gq.Level),
			RemainingPercent: gq.Percent(),
			Window:           gq.Binding.Window,
			ResetTime:        formatQuotaTime(gq.Binding.ResetTime),
			Description:      gq.Group.Description,
			Buckets:          make([]usageBucketOutput, 0, len(gq.Buckets)),
		}
		for _, b := range gq.Buckets {
			g.Buckets = append(g.Buckets, usageBucketOutput{
				ID:                b.ID,
				Name:              b.Name,
				Window:            b.Window,
				RemainingFraction: b.RemainingFraction,
				ResetTime:         formatQuotaTime(b.ResetTime),
				Refilled:          b.Refilled,
			})
		}
		out.Groups = append(out.Groups, g)
	}
	return out, nil
}

// --- list ---

type listJobEntry struct {
	JobID          string `json:"job_id"`
	State          string `json:"state"`
	Mode           string `json:"mode"`
	ConversationID string `json:"conversation_id,omitempty"`
	Model          string `json:"model,omitempty"`
	Cwd            string `json:"cwd,omitempty"`
	StartedAt      string `json:"started_at"`
	Elapsed        string `json:"elapsed"`

	startedAt time.Time
}

type listJobsOutput struct {
	Jobs []listJobEntry `json:"jobs"`
}

type listModelEntry struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Pool  string `json:"pool"`
}

type listModelsOutput struct {
	Models []listModelEntry `json:"models"`
}

type listAgentsOutput struct {
	Agents []string `json:"agents"`
}

type listSessionsOutput struct {
	Sessions []manager.Session `json:"sessions"`
}

func modelPool(id string) string {
	lower := strings.ToLower(strings.TrimSpace(id))
	if strings.HasPrefix(lower, "claude-") || strings.HasPrefix(lower, "gpt-") {
		return poolClaudeGPT
	}
	return poolGemini
}

func cmdList(ctx context.Context, args []string, d deps) (any, error) {
	// Support flags both before and after the optional kind argument.
	fs1 := newFlagSet("list")
	cwdFlag := fs1.String("cwd", "", "workspace directory (for agents or sessions)")
	dirFlag := fs1.String("dir", "", "workspace directory filter (for sessions)")
	if err := fs1.Parse(args); err != nil {
		return nil, err
	}

	kind := "jobs"
	if fs1.NArg() > 0 {
		kind = fs1.Arg(0)
		if fs1.NArg() > 1 {
			fs2 := newFlagSet("list")
			cwd2 := fs2.String("cwd", *cwdFlag, "workspace directory (for agents or sessions)")
			dir2 := fs2.String("dir", *dirFlag, "workspace directory filter (for sessions)")
			if err := fs2.Parse(fs1.Args()[1:]); err != nil {
				return nil, err
			}
			if fs2.NArg() > 0 {
				return nil, fmt.Errorf("unexpected extra argument %q", fs2.Arg(0))
			}
			*cwdFlag = *cwd2
			*dirFlag = *dir2
		}
	}

	switch kind {
	case "jobs", "models", "agents", "sessions":
	default:
		return nil, fmt.Errorf("invalid list kind %q: want jobs, models, agents, or sessions", kind)
	}

	cfg, mgr, err := resolveManager(d, false)
	if err != nil {
		return nil, err
	}

	switch kind {
	case "jobs":
		return listJobs(cfg.StateDir, mgr)
	case "models":
		models, err := mgr.ListModels(ctx)
		if err != nil {
			return nil, err
		}
		out := listModelsOutput{Models: make([]listModelEntry, 0, len(models))}
		for _, m := range models {
			out.Models = append(out.Models, listModelEntry{
				ID:    m.ID,
				Label: m.Label,
				Pool:  modelPool(m.ID),
			})
		}
		return out, nil
	case "agents":
		agents, err := mgr.ListAgents(ctx, *cwdFlag)
		if err != nil {
			return nil, err
		}
		if agents == nil {
			agents = []string{}
		}
		return listAgentsOutput{Agents: agents}, nil
	default: // "sessions"
		filter := *dirFlag
		if filter == "" {
			filter = *cwdFlag
		}
		sessions, err := mgr.ListSessions(filter)
		if err != nil {
			return nil, err
		}
		if sessions == nil {
			sessions = []manager.Session{}
		}
		return listSessionsOutput{Sessions: sessions}, nil
	}
}

func listJobs(stateDir string, mgr *manager.Manager) (listJobsOutput, error) {
	store := jobstore.New(stateDir)
	ids, err := store.List()
	if err != nil {
		return listJobsOutput{}, fmt.Errorf("list jobs: %w", err)
	}

	entries := make([]listJobEntry, 0, len(ids))
	for _, id := range ids {
		meta, merr := store.Load(id)
		if merr != nil {
			continue
		}
		st, serr := mgr.Status(id)
		if serr != nil {
			continue
		}
		entries = append(entries, listJobEntry{
			JobID:          id,
			State:          st.State,
			Mode:           commandToMode(meta.Command),
			ConversationID: st.ConversationID,
			Model:          st.Model,
			Cwd:            meta.Cwd,
			StartedAt:      meta.StartedAt.UTC().Format(time.RFC3339),
			Elapsed:        st.Elapsed.Round(time.Second).String(),
			startedAt:      meta.StartedAt,
		})
	}

	// Running jobs first, then newest StartedAt first, with JobID as tiebreaker.
	slices.SortFunc(entries, func(a, b listJobEntry) int {
		aRun := a.State == manager.StateRunning
		bRun := b.State == manager.StateRunning
		if aRun != bRun {
			if aRun {
				return -1
			}
			return 1
		}
		if !a.startedAt.Equal(b.startedAt) {
			if a.startedAt.After(b.startedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.JobID, a.JobID)
	})

	return listJobsOutput{Jobs: entries}, nil
}

// --- install-hooks ---

func cmdInstallHooks(args []string, stdout io.Writer) int {
	fs := newFlagSet("install-hooks")
	botFlag := fs.String("bot", "", "bot name for per-bot env file")
	hooksFileFlag := fs.String("hooks-file", "", "path to agy hooks.json")
	dirFlag := fs.String("dir", "", "directory for hook scripts and bot env files")
	dryRunFlag := fs.Bool("dry-run", false, "print merged hooks.json without writing files")

	if err := fs.Parse(args); err != nil {
		return writeError(stdout, err)
	}
	if fs.NArg() > 0 {
		return writeError(stdout, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}

	hooksFile := *hooksFileFlag
	dir := *dirFlag
	if hooksFile == "" || dir == "" {
		defHooks, defDir, err := hookscripts.DefaultPaths()
		if err != nil {
			return writeError(stdout, err)
		}
		if hooksFile == "" {
			hooksFile = defHooks
		}
		if dir == "" {
			dir = defDir
		}
	}

	res, err := hookscripts.Install(hookscripts.InstallOptions{
		Bot:       *botFlag,
		HooksFile: hooksFile,
		Dir:       dir,
		DryRun:    *dryRunFlag,
	})
	if err != nil {
		return writeError(stdout, err)
	}

	if *dryRunFlag {
		_, _ = io.WriteString(stdout, res.MergedHooksJSON)
		return 0
	}
	return writeJSON(stdout, res)
}
