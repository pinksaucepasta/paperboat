package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// firstScreen ends the first install: how to get in, and what to do next.
func firstScreen(ctx context.Context, dir string, c containers.ServerConfig, databaseHere bool, out io.Writer) {
	var link, refusal bytes.Buffer
	fmt.Fprint(out, "\nPaperboat is set up.\n\n")
	// The server serves by now: a link that cannot be made is a line to run, not a failed install.
	if err := containers.AdminLink(ctx, dir, "", false, &link, &refusal); err != nil {
		fmt.Fprintf(out, "The link for the first admin could not be made (%s). Run: sudo pbh admin link\n\n", strings.TrimSpace(refusal.String()+" "+err.Error()))
	} else {
		fmt.Fprintf(out, "Make the first admin (%s) with this link. sudo pbh admin link makes a new one.\n\n%s\n", c.Email, link.String())
	}
	fmt.Fprintf(out, "Admin panel  https://%s\n", c.AdminHost())
	if c.Images.Console != "" {
		fmt.Fprintf(out, "Console      https://%s\n\nAdd a computer: in the console, choose Add a machine and run the line it shows on that computer.\n", c.ConsoleHost())
	} else {
		fmt.Fprintf(out, "\nAdd a computer: install pb on it, then run: pb login --server https://%s\n", c.APIHost())
	}
	if !databaseHere {
		fmt.Fprintln(out, "Have the database backed up where it runs: pbh does not do it.")
	}
	if c.TLS == containers.TLSInternal {
		// Only the CA certificate (public) is printed or copied, never the proxy's key.
		ca := containers.ProxyCAFile(dir)
		fmt.Fprintf(out, "Certificates come from this server's own CA, which every client must trust. On a Linux client:\n  sudo cp %s /usr/local/share/ca-certificates/paperboat.crt && sudo update-ca-certificates\nOn edges and relays pass it as pbh install --control-ca %s.\n", ca, ca)
	}
}
