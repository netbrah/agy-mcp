//go:build linux || darwin

package mcptools

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

// agy_steer on a running job returns the manager's ack plus the pending count,
// and the message is on disk where the hook will look for it.
func TestSteerToolQueuesForRunningJob(t *testing.T) {
	mgr, stateDir := newTestManager(t, testutil.FakeAgy{Stdout: "OK", Exit: 0, Sleep: 30 * time.Second})
	cs := connect(t, mgr, nil)
	id := startJob(t, cs)
	killJobGroup(t, stateDir, id)
	waitForRunningJob(t, mgr, stateDir, 5*time.Second)

	for i, target := range []string{"", "worker-a"} {
		args := map[string]any{"job_id": id, "message": "focus on the parser"}
		if target != "" {
			args["target"] = target
		}
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: toolAgySteer, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("agy_steer: err=%v res=%s", err, callToolErrorText(err, res))
		}
		out := structMap(t, res.StructuredContent)
		if out["job_id"] != id {
			t.Fatalf("job_id = %v, want %s", out["job_id"], id)
		}
		if mid, _ := out["message_id"].(string); mid == "" {
			t.Fatalf("no message_id: %v", out)
		}
		if got, _ := out["target"].(string); got != target {
			t.Fatalf("target = %q, want %q", got, target)
		}
		path, _ := out["path"].(string)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("queued file %q: %v", path, err)
		}
		// No hook runs against the fake agy, so every message stays pending.
		if got, want := fmt.Sprint(out["pending"]), fmt.Sprint(i+1); got != want {
			t.Fatalf("pending = %s (%T), want %s", got, out["pending"], want)
		}
	}
}
