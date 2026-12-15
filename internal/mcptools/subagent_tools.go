package mcptools

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tphakala/agy-mcp/v2/internal/config"
	"github.com/tphakala/agy-mcp/v2/internal/jobstore"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
)

// Tool names for the subagent-shaped MCP surface (SPEC.md).
const (
	toolAgyStart = "agy_start"
	toolAgyCheck = "agy_check"
	toolAgyStop  = "agy_stop"
	toolAgyList  = "agy_list"
)

// Verbatim tool descriptions from SPEC.md (lines 34, 35, 37, 38).
const (
	descAgyStart = "Start an Antigravity (agy) agent in the background and return its job_id at once. The bot that owns hook_env is woken when the job finishes (a done or failed webhook), so do not poll; use agy_check only to diagnose a stall. host: bot (default; this machine) | mac (refused here: run agy-sub start through the Mac shell) | remote (not implemented yet). mode: plain (default; prompt sent literally) | boost (hard rather than broad: root-cause debugging, race conditions, algorithms, tightly coupled refactors; paid plans) | swarm (broad work that splits cleanly across files, packages, test suites or questions; named workers and a verifier on a shared board; uses quota much faster than one conversation) | teamwork (hours-to-days, multi-milestone projects; starts with [skip-interview] because nobody can answer the interview headless) | goal (long-running objective; agy keeps working until it has verified every deliverable, so state explicit, checkable completion criteria; no iteration cap; no skip_interview needed) | workflow (many independent pieces or staged steps driven by a short Python script; parallel() cancels the rest when one item fails). prompt: the whole task; the agent cannot see your conversation. cwd: absolute directory. model: an id from agy_list kind=models. effort: low|medium|high|xhigh (xhigh only on Neon and Hydrogen). resume: a job_id or conversation_id to continue with its context kept. hook_env: the bot's env file; defaults to the server's AGY_BOT_HOOK_ENV. priority, json_schema, timeout, agent, sandbox, isolated: as in agy_run."
	descAgyCheck = "Status of one job: state (running|done|failed|cancelled), host, mode, conversation_id, elapsed, the last 10 progress events (tool steps, worker stops, steers), pending steer count, and the result once done. For diagnosing stalls; completion wakes you without it."
	descAgyStop  = "Stop one job (job_id) or every running job (all=true). Kills the agy process tree; partial output stays readable in agy_check."
	descAgyList  = "kind=jobs (newest first, running first) | models (ids with effort variants and quota pool) | agents (for cwd) | sessions (resumable conversations)."
)

const (
	subagentHostBot    = "bot"
	subagentHostMac    = "mac"
	subagentHostRemote = "remote"

	subagentModePlain    = "plain"
	subagentModeBoost    = "boost"
	subagentModeSwarm    = "swarm"
	subagentModeTeamwork = "teamwork"
	subagentModeGoal     = "goal"
	subagentModeWorkflow = "workflow"

	commandRunWorkflow = "run-workflow"

	listKindJobs     = "jobs"
	listKindModels   = "models"
	listKindAgents   = "agents"
	listKindSessions = "sessions"

	quotaPoolClaudeGPT = "Claude and GPT models"
	quotaPoolGemini    = "Gemini Models"

	envBotHookEnv = "AGY_BOT_HOOK_ENV"

	// maxCheckEvents bounds how many trailing non-empty lines agy_check reads
	// from events.ndjson (SPEC.md).
	maxCheckEvents = 10
	// maxEventLineBytes bounds a single events.ndjson line for bufio.Scanner so
	// a large hook summary does not fail the scan at the 64 KiB default.
	maxEventLineBytes = 1 << 20
)

type startInput struct {
	Prompt        string `json:"prompt" jsonschema:"the complete task for the subagent; the agent cannot see this conversation, so include all required context and expected output"`
	Host          string `json:"host,omitempty" jsonschema:"execution host: bot (default, this machine), mac (refused here; run agy-sub start through the Mac shell), or remote (not implemented)"`
	Mode          string `json:"mode,omitempty" jsonschema:"agent execution mode: plain (default), boost, swarm, teamwork, goal, or workflow"`
	SkipInterview *bool  `json:"skip_interview,omitempty" jsonschema:"prefix the prompt with [skip-interview] for slash-command modes; defaults to true when mode is teamwork and false otherwise"`
	Cwd           string `json:"cwd,omitempty" jsonschema:"absolute path of the directory the agent runs in; defaults to the server's working directory; refused with isolated"`
	Model         string `json:"model,omitempty" jsonschema:"agy model id from agy_list kind=models; omit to use the server or agy default"`
	Effort        string `json:"effort,omitempty" jsonschema:"reasoning effort level: low, medium, high or xhigh; omit to use agy's default"`
	Resume        string `json:"resume,omitempty" jsonschema:"job_id or conversation_id to continue with its earlier context kept"`
	HookEnv       string `json:"hook_env,omitempty" jsonschema:"path to the bot's webhook env file exported to agy as AGY_BOT_HOOK_ENV; defaults to the server's AGY_BOT_HOOK_ENV"`
	Priority      string `json:"priority,omitempty" jsonschema:"normal (default) or optional; optional refuses to start when the model's quota group is low, critical or exhausted"`
	JSONSchema    string `json:"json_schema,omitempty" jsonschema:"optional inline JSON Schema string or path to a schema file constraining the final structured result"`
	Timeout       string `json:"timeout,omitempty" jsonschema:"max wall-clock duration for the job (Go duration, e.g. 20m, max 24h); omit to use the server default"`
	Agent         string `json:"agent,omitempty" jsonschema:"name of a specific agy agent from agy_list kind=agents; omit to use agy's default"`
	Sandbox       bool   `json:"sandbox,omitempty" jsonschema:"run agy with its terminal sandbox enabled; off by default"`
	Isolated      bool   `json:"isolated,omitempty" jsonschema:"run agy in a fresh empty directory with no workspace rules or hooks; refused together with cwd"`
	DisableMemory *bool  `json:"disable_memory,omitempty" jsonschema:"pass agy's --disable-memory flag so subagent runs stay stateless across unrelated tasks; defaults to true"`
}

type startOutput struct {
	JobID          string              `json:"job_id" jsonschema:"handle for this job; pass it to agy_check, agy_steer, agy_stop or agy_start resume"`
	ConversationID string              `json:"conversation_id,omitempty" jsonschema:"conversation id for this run; may be empty briefly if agy had not named the conversation before the short wait expired"`
	State          string              `json:"state" jsonschema:"job state right after starting (running)"`
	Host           string              `json:"host" jsonschema:"host where the job is running (bot)"`
	Mode           string              `json:"mode" jsonschema:"effective mode for this job: plain, boost, swarm, teamwork, goal or workflow"`
	Quota          *quotaSummaryOutput `json:"quota,omitempty" jsonschema:"agy quota per group as the server last read it (see agy_usage); absent when no recent reading exists"`
}

type checkInput struct {
	JobID string `json:"job_id" jsonschema:"job id returned by agy_start"`
}

type checkOutput struct {
	JobID string `json:"job_id" jsonschema:"job id that was checked"`
	Host  string `json:"host" jsonschema:"host where the job ran (bot)"`
	Mode  string `json:"mode" jsonschema:"mode the job ran in: plain, boost, swarm, teamwork, goal or workflow"`
	statusOutput
	Events        []any `json:"events" jsonschema:"up to the last 10 non-empty progress events from events.ndjson; empty array when none exist"`
	PendingSteers int   `json:"pending_steers" jsonschema:"number of pending steer message JSON files currently queued in the job's inbox"`
}

type stopInput struct {
	JobID string `json:"job_id,omitempty" jsonschema:"job id to stop; mutually exclusive with all"`
	All   bool   `json:"all,omitempty" jsonschema:"when true, stop every currently running job; mutually exclusive with job_id"`
}

type stopError struct {
	JobID string `json:"job_id" jsonschema:"job id that could not be stopped"`
	Error string `json:"error" jsonschema:"error message describing why stopping this job failed"`
}

type stopOutput struct {
	Stopped []string    `json:"stopped" jsonschema:"job ids for which stop was requested; empty when all=true found no running jobs"`
	State   string      `json:"state,omitempty" jsonschema:"state right after requesting stop on a single job_id; omitted when all=true"`
	Errors  []stopError `json:"errors,omitempty" jsonschema:"per-job stop errors encountered when all=true; omitted when all stops succeeded"`
}

type listInput struct {
	Kind  string `json:"kind" jsonschema:"what to list: jobs, models, agents or sessions"`
	Cwd   string `json:"cwd,omitempty" jsonschema:"optional directory filter: includes project agents for kind=agents, filters workspace for kind=sessions, and filters job cwd for kind=jobs"`
	Limit int    `json:"limit,omitempty" jsonschema:"optional maximum number of items to return; must be non-negative (0 means no limit)"`
}

type listJobItem struct {
	JobID          string `json:"job_id" jsonschema:"job identifier"`
	State          string `json:"state" jsonschema:"current state: running, done, failed or cancelled"`
	Host           string `json:"host" jsonschema:"host where the job ran (bot)"`
	Mode           string `json:"mode" jsonschema:"mode the job ran in: plain, boost, swarm, teamwork, goal or workflow"`
	Model          string `json:"model,omitempty" jsonschema:"resolved model id for this job, if pinned"`
	Cwd            string `json:"cwd,omitempty" jsonschema:"working directory the job ran in"`
	ConversationID string `json:"conversation_id,omitempty" jsonschema:"conversation id for this job, if known"`
	StartedAt      string `json:"started_at,omitempty" jsonschema:"UTC RFC3339 timestamp when the job started"`
	Elapsed        string `json:"elapsed" jsonschema:"wall-clock duration of the job, frozen once terminal"`
}

type listModelItem struct {
	ID    string `json:"id" jsonschema:"model id accepted by agy_start"`
	Label string `json:"label" jsonschema:"display label printed by agy; empty when agy printed none"`
	Pool  string `json:"pool" jsonschema:"quota pool this model draws from: Claude and GPT models or Gemini Models"`
}

type listOutput struct {
	Kind     string             `json:"kind" jsonschema:"which resource kind was listed: jobs, models, agents or sessions"`
	Jobs     *[]listJobItem     `json:"jobs,omitempty" jsonschema:"jobs ordered running first, then newest first; present when kind is jobs"`
	Models   *[]listModelItem   `json:"models,omitempty" jsonschema:"available agy models with quota pools; present when kind is models"`
	Agents   *[]string          `json:"agents,omitempty" jsonschema:"available agy agent names; present when kind is agents"`
	Sessions *[]manager.Session `json:"sessions,omitempty" jsonschema:"known resumable conversations; present when kind is sessions"`
}

// registerSubagentTools adds agy_start, agy_check, agy_stop and agy_list
// (SPEC.md). Owned by piece "surface".
func registerSubagentTools(s *mcp.Server, mgr *manager.Manager) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        toolAgyStart,
		Title:       "Start an agy subagent",
		Annotations: annDelegate,
		Description: descAgyStart,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in startInput) (*mcp.CallToolResult, startOutput, error) {
		out, err := handleAgyStart(ctx, mgr, in)
		if err != nil {
			return nil, startOutput{}, err
		}
		return nil, out, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        toolAgyCheck,
		Title:       "Check an agy subagent job",
		Annotations: annReadLocal,
		Description: descAgyCheck,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in checkInput) (*mcp.CallToolResult, checkOutput, error) {
		out, err := handleAgyCheck(ctx, mgr, in)
		if err != nil {
			return nil, checkOutput{}, err
		}
		return nil, out, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        toolAgyStop,
		Title:       "Stop an agy subagent job",
		Annotations: annCancel,
		Description: descAgyStop,
	}, func(_ context.Context, _ *mcp.CallToolRequest, in stopInput) (*mcp.CallToolResult, stopOutput, error) {
		out, err := handleAgyStop(mgr, in)
		if err != nil {
			return nil, stopOutput{}, err
		}
		return nil, out, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        toolAgyList,
		Title:       "List agy jobs, models, agents or sessions",
		Annotations: annReadExternal,
		Description: descAgyList,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listInput) (*mcp.CallToolResult, listOutput, error) {
		out, err := handleAgyList(ctx, mgr, in)
		if err != nil {
			return nil, listOutput{}, err
		}
		return nil, out, nil
	})
}

func handleAgyStart(ctx context.Context, mgr *manager.Manager, in startInput) (startOutput, error) {
	req, mode, err := in.toStartRequest(mgr)
	if err != nil {
		return startOutput{}, err
	}
	job, err := mgr.StartJob(req)
	if err != nil {
		return startOutput{}, err
	}
	return startOutput{
		JobID:          job.ID,
		ConversationID: mgr.AwaitConversationID(ctx, job),
		State:          job.State,
		Host:           subagentHostBot,
		Mode:           mode,
		Quota:          quotaFor(mgr),
	}, nil
}

// toStartRequest validates agy_start inputs, resolves defaults and resume, and
// builds the manager.StartRequest together with the normalized mode name.
func (in startInput) toStartRequest(mgr *manager.Manager) (manager.StartRequest, string, error) {
	if strings.TrimSpace(in.Prompt) == "" {
		return manager.StartRequest{}, "", errors.New("prompt is required")
	}
	if err := validateSubagentHost(in.Host); err != nil {
		return manager.StartRequest{}, "", err
	}
	mode, command, err := parseSubagentMode(in.Mode)
	if err != nil {
		return manager.StartRequest{}, "", err
	}
	if in.Effort != "" && !slices.Contains(agyEfforts, in.Effort) {
		return manager.StartRequest{}, "", fmt.Errorf("invalid effort %q: want one of %s", in.Effort, strings.Join(agyEfforts, ", "))
	}
	if in.Priority != "" && in.Priority != manager.PriorityNormal && in.Priority != manager.PriorityOptional {
		return manager.StartRequest{}, "", fmt.Errorf("invalid priority %q: want %s or %s", in.Priority, manager.PriorityNormal, manager.PriorityOptional)
	}
	var timeout time.Duration
	if in.Timeout != "" {
		d, err := parsePositiveDuration("timeout", in.Timeout, "20m")
		if err != nil {
			return manager.StartRequest{}, "", err
		}
		if d > manager.MaxJobTimeout {
			return manager.StartRequest{}, "", fmt.Errorf("timeout %q exceeds the maximum of %s", in.Timeout, manager.MaxJobTimeout)
		}
		timeout = d
	}

	// teamwork runs headless where nobody can answer an interactive interview,
	// so skip_interview defaults to true for teamwork and false otherwise.
	skipInterview := mode == subagentModeTeamwork
	if in.SkipInterview != nil {
		skipInterview = *in.SkipInterview
	}

	// Subagent jobs default to stateless runs unless the caller explicitly opts
	// into agy's cross-session memory.
	disableMemory := true
	if in.DisableMemory != nil {
		disableMemory = *in.DisableMemory
	}

	hookEnv := in.HookEnv
	if hookEnv == "" {
		hookEnv = os.Getenv(envBotHookEnv)
	}

	convID, err := resolveResumeConversationID(mgr, in.Resume)
	if err != nil {
		return manager.StartRequest{}, "", err
	}

	req := manager.StartRequest{
		Prompt:         in.Prompt,
		Model:          in.Model,
		Effort:         in.Effort,
		Agent:          in.Agent,
		Sandbox:        in.Sandbox,
		Isolated:       in.Isolated,
		ConversationID: convID,
		JSONSchema:     in.JSONSchema,
		Priority:       in.Priority,
		Cwd:            in.Cwd,
		Timeout:        timeout,
		Command:        command,
		SkipInterview:  skipInterview,
		HookEnv:        hookEnv,
		DisableMemory:  disableMemory,
	}
	return req, mode, nil
}

func validateSubagentHost(host string) error {
	switch host {
	case "", subagentHostBot:
		return nil
	case subagentHostMac:
		return errors.New(`host "mac" cannot be launched from this MCP server: run agy-sub start through the Mac shell instead`)
	case subagentHostRemote:
		return errors.New(`host "remote": not implemented`)
	default:
		return fmt.Errorf("invalid host %q: want %s, %s or %s", host, subagentHostBot, subagentHostMac, subagentHostRemote)
	}
}

func parseSubagentMode(raw string) (mode, command string, err error) {
	switch raw {
	case "", subagentModePlain:
		return subagentModePlain, "", nil
	case subagentModeBoost:
		return subagentModeBoost, subagentModeBoost, nil
	case subagentModeSwarm:
		return subagentModeSwarm, subagentModeSwarm, nil
	case subagentModeTeamwork:
		return subagentModeTeamwork, subagentModeTeamwork, nil
	case subagentModeGoal:
		return subagentModeGoal, subagentModeGoal, nil
	case subagentModeWorkflow:
		return subagentModeWorkflow, commandRunWorkflow, nil
	default:
		return "", "", fmt.Errorf("invalid mode %q: want %s, %s, %s, %s, %s or %s",
			raw, subagentModePlain, subagentModeBoost, subagentModeSwarm, subagentModeTeamwork, subagentModeGoal, subagentModeWorkflow)
	}
}

func commandToMode(command string) string {
	switch command {
	case "":
		return subagentModePlain
	case commandRunWorkflow:
		return subagentModeWorkflow
	default:
		return command
	}
}

// resolveResumeConversationID resolves a resume token that may be either an
// existing job_id in mgr's store or a raw agy conversation_id. If the token
// matches an existing job that has not named a conversation yet, it returns an
// error rather than passing the job_id through to agy as a bogus conversation.
func resolveResumeConversationID(mgr *manager.Manager, resume string) (string, error) {
	if resume == "" {
		return "", nil
	}
	if mgr == nil {
		return resume, nil
	}
	st, err := mgr.Status(resume)
	if err == nil {
		if st.ConversationID == "" {
			return "", fmt.Errorf("job %q has no conversation_id yet; wait until agy names the conversation before resuming", resume)
		}
		return st.ConversationID, nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, jobstore.ErrInvalidID) {
		return resume, nil
	}
	return "", fmt.Errorf("resolve resume %q: %w", resume, err)
}

func handleAgyCheck(ctx context.Context, mgr *manager.Manager, in checkInput) (checkOutput, error) {
	if strings.TrimSpace(in.JobID) == "" {
		return checkOutput{}, errors.New("job_id is required")
	}
	st, err := mgr.Status(in.JobID)
	if err != nil {
		return checkOutput{}, err
	}
	if st.State != manager.StateRunning {
		markCollected(ctx, mgr, in.JobID)
	}
	statusOut := toStatusOutput(st)
	statusOut.Quota = quotaFor(mgr)

	mode := subagentModePlain
	events := make([]any, 0)
	pendingSteers := 0

	if store, ok := jobstoreForManager(mgr); ok {
		if meta, merr := store.Load(in.JobID); merr == nil {
			mode = commandToMode(meta.Command)
		}
		if jobDir, derr := store.Dir(in.JobID); derr == nil {
			ev, eerr := readLastEvents(filepath.Join(jobDir, jobstore.EventsFile), maxCheckEvents)
			if eerr != nil {
				return checkOutput{}, fmt.Errorf("read job %s events: %w", in.JobID, eerr)
			}
			events = ev
			pending, perr := countPendingSteers(filepath.Join(jobDir, jobstore.InboxDir))
			if perr != nil {
				return checkOutput{}, fmt.Errorf("read job %s inbox: %w", in.JobID, perr)
			}
			pendingSteers = pending
		}
	}

	return checkOutput{
		JobID:         in.JobID,
		Host:          subagentHostBot,
		Mode:          mode,
		statusOutput:  statusOut,
		Events:        events,
		PendingSteers: pendingSteers,
	}, nil
}

// readLastEvents reads up to limit trailing non-empty lines from an NDJSON
// events file. A missing file yields an empty non-nil slice. Each line is
// decoded as JSON when valid, or wrapped as {"raw": line} so a malformed hook
// line never breaks status inspection.
func readLastEvents(path string, limit int) ([]any, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return make([]any, 0), nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	ring := make([]string, limit)
	var count int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxEventLineBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		ring[count%limit] = line
		count++
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	total := min(count, limit)
	start := 0
	if count > limit {
		start = count % limit
	}
	out := make([]any, 0, total)
	for i := range total {
		line := ring[(start+i)%limit]
		var v any
		if err := json.Unmarshal([]byte(line), &v); err == nil {
			out = append(out, v)
		} else {
			out = append(out, map[string]any{"raw": line})
		}
	}
	return out, nil
}

// countPendingSteers counts regular .json files sitting directly in a job's
// inbox directory, ignoring subdirectories such as claimed/ and non-JSON files
// such as atomic-write temporaries.
func countPendingSteers(inboxDir string) (int, error) {
	entries, err := os.ReadDir(inboxDir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	pending := 0
	for _, e := range entries {
		if e.IsDir() || !e.Type().IsRegular() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".json") {
			pending++
		}
	}
	return pending, nil
}

func handleAgyStop(mgr *manager.Manager, in stopInput) (stopOutput, error) {
	jobID := strings.TrimSpace(in.JobID)
	if jobID != "" && in.All {
		return stopOutput{}, errors.New("job_id and all are mutually exclusive: specify either job_id or all=true")
	}
	if jobID == "" && !in.All {
		return stopOutput{}, errors.New("either job_id or all=true is required")
	}
	if jobID != "" {
		if err := mgr.Cancel(jobID); err != nil {
			return stopOutput{}, err
		}
		state := "unknown"
		if s, err := mgr.State(jobID); err == nil {
			state = s
		}
		_ = mgr.MarkDismissed(jobID)
		return stopOutput{
			Stopped: []string{jobID},
			State:   state,
		}, nil
	}

	store, ok := jobstoreForManager(mgr)
	if !ok {
		return stopOutput{}, errors.New("cannot locate job store to stop all running jobs")
	}
	ids, err := store.List()
	if err != nil {
		return stopOutput{}, fmt.Errorf("list jobs: %w", err)
	}
	// Process newest ids first for deterministic output.
	slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(b, a) })

	stopped := make([]string, 0)
	var stopErrs []stopError
	for _, id := range ids {
		st, err := mgr.State(id)
		if err != nil || st != manager.StateRunning {
			continue
		}
		if err := mgr.Cancel(id); err != nil {
			stopErrs = append(stopErrs, stopError{JobID: id, Error: err.Error()})
			continue
		}
		_ = mgr.MarkDismissed(id)
		stopped = append(stopped, id)
	}
	return stopOutput{
		Stopped: stopped,
		Errors:  stopErrs,
	}, nil
}

func handleAgyList(ctx context.Context, mgr *manager.Manager, in listInput) (listOutput, error) {
	if in.Limit < 0 {
		return listOutput{}, fmt.Errorf("invalid limit %d: must be non-negative", in.Limit)
	}
	switch in.Kind {
	case listKindJobs:
		jobs, err := listSubagentJobs(mgr, in.Cwd, in.Limit)
		if err != nil {
			return listOutput{}, err
		}
		return listOutput{Kind: listKindJobs, Jobs: &jobs}, nil
	case listKindModels:
		models, err := mgr.ListModels(ctx)
		if err != nil {
			return listOutput{}, err
		}
		if in.Limit > 0 && len(models) > in.Limit {
			models = models[:in.Limit]
		}
		items := make([]listModelItem, 0, len(models))
		for _, mo := range models {
			items = append(items, listModelItem{
				ID:    mo.ID,
				Label: mo.Label,
				Pool:  modelQuotaPool(mo.ID),
			})
		}
		return listOutput{Kind: listKindModels, Models: &items}, nil
	case listKindAgents:
		agents, err := mgr.ListAgents(ctx, in.Cwd)
		if err != nil {
			return listOutput{}, err
		}
		if agents == nil {
			agents = make([]string, 0)
		}
		if in.Limit > 0 && len(agents) > in.Limit {
			agents = agents[:in.Limit]
		}
		return listOutput{Kind: listKindAgents, Agents: &agents}, nil
	case listKindSessions:
		sessions, err := mgr.ListSessions(in.Cwd)
		if err != nil {
			return listOutput{}, err
		}
		if sessions == nil {
			sessions = make([]manager.Session, 0)
		}
		if in.Limit > 0 && len(sessions) > in.Limit {
			sessions = sessions[:in.Limit]
		}
		return listOutput{Kind: listKindSessions, Sessions: &sessions}, nil
	default:
		return listOutput{}, fmt.Errorf("invalid kind %q: want %s, %s, %s or %s",
			in.Kind, listKindJobs, listKindModels, listKindAgents, listKindSessions)
	}
}

func listSubagentJobs(mgr *manager.Manager, filterCwd string, limit int) ([]listJobItem, error) {
	store, ok := jobstoreForManager(mgr)
	if !ok {
		return nil, errors.New("cannot locate job store to list jobs")
	}
	ids, err := store.List()
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	cleanFilter := ""
	if filterCwd != "" {
		cleanFilter = canonicalDir(filterCwd)
	}

	type jobEntry struct {
		item      listJobItem
		startedAt time.Time
	}
	entries := make([]jobEntry, 0, len(ids))
	for _, id := range ids {
		meta, err := store.Load(id)
		if err != nil {
			continue
		}
		if cleanFilter != "" && canonicalDir(meta.Cwd) != cleanFilter {
			continue
		}
		state, err := mgr.State(id)
		if err != nil {
			continue
		}
		convID := meta.ConversationID
		if convID == "" {
			if dir, derr := store.Dir(id); derr == nil {
				if p, ok := jobstore.ReadProgressDir(dir); ok {
					convID = p.ConversationID
				}
			}
		}
		elapsed := time.Since(meta.StartedAt)
		if state != manager.StateRunning {
			if end, ok := store.CompletedAt(id); ok {
				elapsed = max(end.Sub(meta.StartedAt), 0)
			}
		}
		startedAt := ""
		if !meta.StartedAt.IsZero() {
			startedAt = meta.StartedAt.UTC().Format(time.RFC3339)
		}
		entries = append(entries, jobEntry{
			item: listJobItem{
				JobID:          id,
				State:          state,
				Host:           subagentHostBot,
				Mode:           commandToMode(meta.Command),
				Model:          meta.Model,
				Cwd:            meta.Cwd,
				ConversationID: convID,
				StartedAt:      startedAt,
				Elapsed:        elapsed.Round(time.Second).String(),
			},
			startedAt: meta.StartedAt,
		})
	}

	// SPEC.md: running jobs first, then newest first within each group.
	slices.SortFunc(entries, func(a, b jobEntry) int {
		aRun := a.item.State == manager.StateRunning
		bRun := b.item.State == manager.StateRunning
		if aRun != bRun {
			if aRun {
				return -1
			}
			return 1
		}
		if c := b.startedAt.Compare(a.startedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.item.JobID, a.item.JobID)
	})
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	jobs := make([]listJobItem, 0, len(entries))
	for _, e := range entries {
		jobs = append(jobs, e.item)
	}
	return jobs, nil
}

func modelQuotaPool(id string) string {
	lower := strings.ToLower(id)
	if strings.HasPrefix(lower, "claude-") || strings.HasPrefix(lower, "gpt-") {
		return quotaPoolClaudeGPT
	}
	return quotaPoolGemini
}

func canonicalDir(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return filepath.Clean(dir)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

// jobstoreForManager opens a jobstore.Store rooted at mgr's configured StateDir.
// Manager does not export StateDir on this branch, so we read mgr.cfg.StateDir
// via reflect (safe for string access on an unexported struct field) and fall
// back to config.ResolveWait when unavailable.
func jobstoreForManager(mgr *manager.Manager) (*jobstore.Store, bool) {
	if mgr != nil {
		v := reflect.ValueOf(mgr)
		if v.Kind() == reflect.Pointer && !v.IsNil() {
			if cfg := v.Elem().FieldByName("cfg"); cfg.IsValid() {
				if sd := cfg.FieldByName("StateDir"); sd.IsValid() && sd.Kind() == reflect.String {
					if s := sd.String(); s != "" {
						return jobstore.New(s), true
					}
				}
			}
		}
	}
	if cfg, err := config.ResolveWait(); err == nil && cfg.StateDir != "" {
		return jobstore.New(cfg.StateDir), true
	}
	return nil, false
}
