//go:build !windows

package rootupdate

import (
	"context"
	"net"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// dialWork reaches the host child's work socket; a listener that is not the recorded login user (a socket another
// account bound in RunDir()/user) is refused.
func dialWork(ctx context.Context, _ string) (net.Conn, error) {
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", statedir.WorkSocket())
	if err != nil {
		return nil, err
	}
	if err := localapi.CheckListener(connection); err != nil {
		_ = connection.Close()
		return nil, err
	}
	return connection, nil
}
