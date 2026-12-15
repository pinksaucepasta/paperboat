package tunnelv1

import (
	"fmt"
	"net"
	"regexp"

	"github.com/pinksaucepasta/paperboat/shared/mcpgate"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// mcpPath is migration 572's mcp_servers_path_check.
var mcpPath = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,255}$`)

// validateMCP checks a tunnel create's mcp block. An MCP server is never public (the edge asks every caller for an
// OAuth token, the peer network for a pb identity), and its origin is plain HTTP on the machine's loopback, the
// address the peer network's machine-service grants reach (migration 572, machine_service_authorities).
func validateMCP(server *tunnelshared.MCP, accessMode string, origin OriginRequest) error {
	if server == nil {
		return nil
	}
	if accessMode != AccessPrivate && accessMode != AccessTeam {
		return fmt.Errorf("%w: an MCP server is private or team, never public", ErrInvalidInput)
	}
	host, _, err := net.SplitHostPort(origin.Address)
	if origin.Scheme != "http" || err != nil || (host != "127.0.0.1" && host != "::1") || origin.HostOverride != nil {
		return fmt.Errorf("%w: an MCP server's origin is http on 127.0.0.1 or [::1]", ErrInvalidInput)
	}
	if !mcpPath.MatchString(server.Path) {
		return fmt.Errorf("%w: mcp.path must start with / and use only URL path characters", ErrInvalidInput)
	}
	if err := mcpgate.ValidTools(server.AllowedTools); err != nil {
		return fmt.Errorf("%w: mcp.allowed_tools: %v", ErrInvalidInput, err)
	}
	return nil
}
