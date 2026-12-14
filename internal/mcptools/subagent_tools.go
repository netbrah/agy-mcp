package mcptools

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tphakala/agy-mcp/v2/internal/manager"
)

// registerSubagentTools adds agy_start, agy_check, agy_stop and agy_list
// (SPEC.md). Owned by piece "surface".
func registerSubagentTools(s *mcp.Server, mgr *manager.Manager) {}
