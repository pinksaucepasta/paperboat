package hostruntimecmd

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// SetRoute is OpSetRoute: store or (empty) clear root/route (statedir.RouteFile), the route every root pb process
// carries on its own requests, the updater's TUF fetches among them. User mode has no root side: paperboatd runs as
// the login user there and reads the config like the host child does.
func (d *paperboatd) SetRoute(_ context.Context, args adminapi.SetRouteArgs) error {
	if !d.platform.Root() {
		return nil
	}
	if args.Route == "" {
		if err := os.Remove(statedir.RouteFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeRootFile(statedir.RouteFile(), []byte(args.Route+"\n"))
}
