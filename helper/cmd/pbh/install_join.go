package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
)

// The install line of the console carries a join token (install.sh takes it from its environment, pbh from a file): the machine is added to the region the
// line was made for as soon as its service runs. The token is never stored and never printed.

const joinPatience = 10 * time.Minute // for a firewall that is being opened; the token lives an hour

var joinRetry = 10 * time.Second

func addJoinFlags(fs *flag.FlagSet) {
	fs.String("api", "", "address of the Paperboat server that made the install line")
	fs.String("join-file", "", "file with the install line's join token; the installer writes it")
	fs.String("proxy-file", "", "file with this network's web proxy, such as http://proxy.example.com:3128; the installer writes it, and pbh keeps it in the settings file")
}

// joinLine is the --api and the token of an install line, both empty without one.
func joinLine(fs *flag.FlagSet) (api, token string, err error) {
	value := func(name string) string {
		if f := fs.Lookup(name); f != nil {
			return f.Value.String()
		}
		return ""
	}
	api, path := value("api"), value("join-file")
	if api == "" && path == "" {
		return "", "", nil
	}
	if api == "" || path == "" {
		return "", "", usage("--api and --join-file go together; copy the whole install line from the console")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", withMessage("read the join token failed; run the install line again", err)
	}
	return api, strings.TrimSpace(string(data)), nil
}

// joinerFromFlags is nil without a join token.
func joinerFromFlags(fs *flag.FlagSet) (*containers.Joiner, error) {
	api, token, err := joinLine(fs)
	if err != nil || api == "" {
		return nil, err
	}
	ca := ""
	if f := fs.Lookup("control-ca"); f != nil {
		ca = f.Value.String()
	}
	joiner, err := containers.NewJoiner(api, token, ca)
	if err != nil {
		return nil, withMessage("the install line is incomplete; copy it again from the console", err)
	}
	return joiner, nil
}

// joinError shows the server's own sentence for a refused install line.
func joinError(err error) error {
	var refused containers.JoinRefused
	if errors.As(err, &refused) {
		return commandError(refused.Message)
	}
	if err != nil {
		return withMessage("could not ask Paperboat about this install line; check this node's network and run the line again", err)
	}
	return nil
}

// prepareJoin asks where the server goes and sets that as the installation's region and name, with both roles: the console chooses
// what runs. An earlier try with the same line keeps its identity, one that was meant for something else is dropped. A machine that is a
// node already is added to the workspace of the line too, and upgraded.
func prepareJoin(ctx context.Context, joiner *containers.Joiner, fs *flag.FlagSet, dir string) error {
	chosen := false
	fs.Visit(func(f *flag.Flag) { chosen = chosen || f.Name == "relay" || f.Name == "edge" || f.Name == "both" })
	if chosen {
		return usage("this install line takes no --relay, --edge or --both: choose what the node runs in the console")
	}
	added, err := selfhost.RuntimeReady(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if added {
		var refused containers.ResponseError
		if _, err := containers.InstallationEpochs(ctx, dir); errors.As(err, &refused) && refused.Status == 401 {
			return commandError("this machine was removed from Paperboat. Run `sudo pbh uninstall --remove-data`, then the install line again")
		}
		return joinError(joiner.AddHere(ctx, dir))
	}
	target, err := joiner.Target(ctx)
	if err != nil {
		return joinError(err)
	}
	for name, value := range map[string]string{"both": "true", "region": target.Region, "name": target.Name} {
		if err := fs.Set(name, value); err != nil {
			return err
		}
	}
	if _, _, err := existingInstallConfig(dir, fs); err != nil {
		return discardFreshInstall(dir)
	}
	return nil
}

// completeJoin has Paperboat add this machine's node, which it does by connecting to it: add asks for that. It keeps trying while
// the port is closed, and says done at the end.
func completeJoin(ctx context.Context, add func(ctx context.Context, address, code string) error, dir, done string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, joinPatience)
	defer cancel()
	code, address, _, err := selfhost.CreateCode(dir)
	if err != nil && !errors.Is(err, selfhost.ErrClaimed) {
		return err
	}
	fmt.Fprintln(out, "Adding this node to Paperboat.")
	said := ""
	for {
		if err == nil {
			err = add(ctx, address, code)
		}
		// An answer that got lost on its way does not matter: what counts is that the claim arrived.
		if ready, _ := selfhost.RuntimeReady(dir); ready {
			fmt.Fprintln(out, done)
			return nil
		}
		var refused containers.JoinRefused
		if errors.As(err, &refused) && !refused.Passing() {
			return joinError(err)
		}
		if err != nil && ctx.Err() == nil && err.Error() != said {
			said = err.Error()
			fmt.Fprintln(out, shown(err)+" Trying again until it works.")
		}
		select {
		case <-ctx.Done():
			if said == "" {
				return ctx.Err()
			}
			return commandError(said + " Then run the install line again.")
		case <-time.After(joinRetry):
		}
		err = nil
	}
}
