package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
	"github.com/spf13/cobra"
)

// The install line of the console, or of the admin panel for a node for everyone, carries a join token (install.sh takes it from its environment, pbh from a file): the machine is added to the region the
// line was made for as soon as its service runs. The token is never stored and never printed.

const joinPatience = 10 * time.Minute // for a firewall that is being opened; the token lives an hour

var joinRetry = 10 * time.Second

func addJoinFlagsC(command *cobra.Command) {
	command.Flags().String("api", "", "address of the Paperboat server that made the install command")
	command.Flags().String("join-file", "", "file with the install command's join token; the installer writes it")
	command.Flags().String("proxy-file", "", "file with this network's internet proxy, such as http://proxy.example.test:3128; the installer writes it (pbh install saves it in the settings file)")
}

// joinLine is the --api and the token of an install line, both empty without one.
func joinLine(src flagSource) (api, token string, err error) {
	api, path := src.flagValue("api"), src.flagValue("join-file")
	if api == "" && path == "" {
		return "", "", nil
	}
	if api == "" || path == "" {
		return "", "", usage("--api and --join-file go together; copy the whole install command again")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", withMessage("could not read the join token file; run the install command again", err)
	}
	return api, strings.TrimSpace(string(data)), nil
}

// joinerFromFlags is nil without a join token.
func joinerFromFlags(src flagSource) (*containers.Joiner, error) {
	api, token, err := joinLine(src)
	if err != nil || api == "" {
		return nil, err
	}
	ca := src.flagValue("control-ca")
	joiner, err := containers.NewJoiner(api, token, ca)
	if err != nil {
		return nil, withMessage("the install command is incomplete; copy it again", err)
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
		return withMessage("could not check this install command with Paperboat; check this machine's network and run the command again", err)
	}
	return nil
}

// checkJoin refuses an install line that this machine cannot use, before anything is changed here: the machine may be a node that runs.
func checkJoin(ctx context.Context, joiner *containers.Joiner, dir string) error {
	added, err := selfhost.RuntimeReady(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if added {
		return joinError(joiner.CheckHere(ctx, dir))
	}
	_, err = joiner.Target(ctx)
	return joinError(err)
}

// prepareJoin asks where the server goes. An earlier try with the same line keeps its identity, one that was meant for something else is
// dropped. A machine that is a node already is added to the workspace of the line too, and upgraded.
func prepareJoin(ctx context.Context, joiner *containers.Joiner, src flagSource, dir string) (target containers.JoinTarget, err error) {
	added, err := selfhost.RuntimeReady(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return target, err
	}
	if added {
		return target, joinError(joiner.AddHere(ctx, dir))
	}
	if target, err = joiner.Target(ctx); err != nil {
		return target, joinError(err)
	}
	c, existing, err := existingInstallConfig(dir, src)
	if err != nil && !existing {
		return target, err // it could not be read, which says nothing about what it is for
	}
	if err != nil || existing && !installedFor(c, target) {
		return target, discardFreshInstall(dir)
	}
	return target, nil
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
	steps.Say(out, "Adding the node")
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
			fmt.Fprintf(out, "Could not add the node yet: %s. Trying again for up to %d minutes; Ctrl+C stops.\n", shown(err), int(joinPatience/time.Minute))
		}
		select {
		case <-ctx.Done():
			if said == "" {
				return ctx.Err()
			}
			return commandError(sentence(said) + " Then run the install command again.")
		case <-time.After(joinRetry):
		}
		err = nil
	}
}
