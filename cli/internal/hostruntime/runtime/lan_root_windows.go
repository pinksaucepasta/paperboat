package runtime

import (
	"net"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
)

// Windows keeps no program from its own network the way macOS does: this process scans and connects by itself.
var (
	scanLAN = lanscan.Scan
	wakeLAN = lanscan.Wake
	macOf   = lanscan.Lookup
	dialLAN = (&net.Dialer{}).DialContext
)
