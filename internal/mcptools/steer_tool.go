package mcptools

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
)

// toolAgySteer is the agy_steer tool name, shared with the tests.
const toolAgySteer = "agy_steer"

// steerDescription is agy_steer's description, verbatim from SPEC.md ("MCP tools
// (descriptions as shipped)"). It names agy_check and agy_start, which the
// subagent tools register.
const steerDescription = "Send a message into a running job without stopping it. It reaches the agent before its next model call (seconds while it works; a long tool call delays it) and stays in the conversation. target: omit for the job's leader, or a conversation id from agy_check (for example one swarm worker). Errors on a finished job; use agy_start resume instead."

// annSteer: queues a message that the running agent will act on, which changes
// what it does, so the tool is not read-only. Nothing is overwritten or undone
// (a steer only adds a turn to the conversation), so it is not destructive. It
// is not idempotent either: a retried call queues a second copy, which the agent
// receives twice. The effect stays on this machine (a file in the job dir).
var annSteer = &mcp.ToolAnnotations{
	DestructiveHint: new(false),
	OpenWorldHint:   new(false),
}

// steerInput is the input for agy_steer. The jsonschema tags are the field docs
// the client sees.
type steerInput struct {
	JobID   string `json:"job_id" jsonschema:"id of the running job to steer, as returned when it was started"`
	Message string `json:"message" jsonschema:"text injected into the agent's conversation as a user message, at most 16 KiB; it is read by an agent that cannot see your conversation, so make it self-contained"`
	Target  string `json:"target,omitempty" jsonschema:"conversation id to steer; omit for the job's leader (root conversation). A swarm worker's conversation id comes from agy_check"`
}

// steerOutput is agy_steer's result: the manager's acknowledgement plus the
// queue depth right after the write.
type steerOutput struct {
	JobID     string `json:"job_id" jsonschema:"the steered job"`
	MessageID string `json:"message_id" jsonschema:"id of the queued message; the steer_delivered progress event carries the same id once the agent receives it"`
	Target    string `json:"target,omitempty" jsonschema:"conversation id the message is addressed to; absent for the job's leader"`
	Path      string `json:"path" jsonschema:"file the message was queued in, under the job's inbox directory"`
	Pending   int    `json:"pending" jsonschema:"messages still waiting for delivery right after this one was queued, this one included unless the agent already picked it up; -1 if the count could not be read"`
}

// registerSteerTool adds agy_steer (SPEC.md). Owned by piece "steer".
func registerSteerTool(s *mcp.Server, mgr *manager.Manager) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        toolAgySteer,
		Title:       "Steer a running agy job",
		Annotations: annSteer,
		Description: steerDescription,
	}, func(_ context.Context, _ *mcp.CallToolRequest, in steerInput) (*mcp.CallToolResult, steerOutput, error) {
		ack, err := mgr.Steer(in.JobID, in.Message, in.Target)
		if err != nil {
			return nil, steerOutput{}, err
		}
		// The message is queued whatever happens next, so a failed count is
		// reported as unknown rather than turning a delivered steer into an error
		// the caller might retry (which would queue it twice).
		pending := -1
		if p, _, err := mgr.SteerState(in.JobID); err == nil {
			pending = p
		}
		return nil, steerOutput{
			JobID:     ack.JobID,
			MessageID: ack.MessageID,
			Target:    ack.Target,
			Path:      ack.Path,
			Pending:   pending,
		}, nil
	})
}
