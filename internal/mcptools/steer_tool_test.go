package mcptools

import (
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// agy_steer is registered from steer_tool.go, which this piece owns, while the
// shared classification tables live in toolquality_test.go, which it does not.
// Registering the tool here keeps TestToolDefinitionsDeclareAnnotations and
// TestToolDefinitionsDescribeThemselves exhaustive without editing that file.
// Fold these entries into the tables when the pieces merge.
func init() {
	wantAnnotations[toolAgySteer] = mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)}
	// The SPEC.md description routes to agy_check (where a worker's conversation
	// id comes from) and agy_start (what to use on a finished job).
	wantSiblings[toolAgySteer] = []string{"agy_check", "agy_start"}
}

func TestSteerToolRegistered(t *testing.T) {
	var steer *mcp.Tool
	for _, tool := range listRegisteredTools(t) {
		if tool.Name == toolAgySteer {
			steer = tool
		}
	}
	if steer == nil {
		t.Fatal("agy_steer is not registered")
	}
	if steer.Description != steerDescription {
		t.Fatalf("description = %q, want the SPEC.md text", steer.Description)
	}
	schema, ok := steer.InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("input schema is %T", steer.InputSchema)
	}
	props, _ := schema["properties"].(map[string]any)
	for _, p := range []string{"job_id", "message", "target"} {
		if _, ok := props[p]; !ok {
			t.Errorf("input schema lacks %q", p)
		}
	}
	raw, _ := schema["required"].([]any)
	required := make([]string, 0, len(raw))
	for _, r := range raw {
		if s, ok := r.(string); ok {
			required = append(required, s)
		}
	}
	slices.Sort(required)
	if !slices.Equal(required, []string{"job_id", "message"}) {
		t.Fatalf("required = %v, want [job_id message] (target is optional)", required)
	}
	out, ok := steer.OutputSchema.(map[string]any)
	if !ok {
		t.Fatalf("output schema is %T", steer.OutputSchema)
	}
	outProps, _ := out["properties"].(map[string]any)
	for _, p := range []string{"job_id", "message_id", "path", "pending"} {
		if _, ok := outProps[p]; !ok {
			t.Errorf("output schema lacks %q", p)
		}
	}
}

// Refusals come back as tool errors the caller can read, not as a transport
// failure: an unknown job and an empty message.
func TestSteerToolRefusals(t *testing.T) {
	cs := connect(t, testManager(t), nil)
	for _, args := range []map[string]any{
		{"job_id": "no-such-job", "message": "hi"},
		{"job_id": "no-such-job", "message": "   "},
	} {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: toolAgySteer, Arguments: args})
		if err != nil {
			t.Fatalf("CallTool(%v): transport error %v", args, err)
		}
		if !res.IsError {
			t.Fatalf("CallTool(%v) succeeded, want a tool error", args)
		}
		if msg := callToolErrorText(err, res); msg == "" {
			t.Fatalf("CallTool(%v): empty error text", args)
		}
	}
}
