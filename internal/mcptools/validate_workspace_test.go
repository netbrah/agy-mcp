package mcptools

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tphakala/agy-mcp/v2/internal/config"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
	"github.com/tphakala/agy-mcp/v2/internal/testutil"
)

// TestStartToolsRejectMissingCwd: every tool that starts a job refuses a cwd (or
// dirs entry) that does not exist, with the path in the error, instead of
// spawning a job that exits 127 and reads as a bad agy path. The agy path is a
// binary that does not exist and no model runs.
func TestStartToolsRejectMissingCwd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("job supervision tests use POSIX paths")
	}
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	mgr := manager.New(config.Config{
		AgyPath: filepath.Join(t.TempDir(), "agy-never-run"), StateDir: testutil.StateDir(t),
		MaxConcurrency: 4, DefaultTimeout: time.Minute,
	})
	cs := connect(t, mgr, nil)
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{toolAgyStart, map[string]any{"prompt": "hi", "cwd": missing}, "cwd does not exist: " + missing},
		{toolAgyRun, map[string]any{"prompt": "hi", "cwd": missing}, "cwd does not exist: " + missing},
		{toolAgyRunSync, map[string]any{"prompt": "hi", "cwd": missing}, "cwd does not exist: " + missing},
		{toolAgyRunSync, map[string]any{"prompt": "hi", "cwd": t.TempDir(), "dirs": []string{missing}}, "add-dir does not exist: " + missing},
		{toolAgyRun, map[string]any{"prompt": "hi", "cwd": t.TempDir(), "dirs": []string{missing}}, "add-dir does not exist: " + missing},
	} {
		t.Run(tc.tool+"/"+tc.want[:7], func(t *testing.T) {
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			var text string
			switch {
			case err != nil:
				text = err.Error()
			case res != nil && res.IsError:
				for _, c := range res.Content {
					if tc, ok := c.(*mcp.TextContent); ok {
						text += tc.Text
					}
				}
			default:
				t.Fatalf("%s accepted a missing directory: %+v", tc.tool, res)
			}
			if !strings.Contains(text, tc.want) {
				t.Fatalf("error = %q, want it to contain %q", text, tc.want)
			}
		})
	}
}
