package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
)

// firstScreen ends the first install: how to get in, and what to do next.
func firstScreen(ctx context.Context, dir string, c containers.ServerConfig, databaseHere bool, out io.Writer) {
	var link, refusal bytes.Buffer
	steps.Last(out)
	fmt.Fprint(out, "\nPaperboat is ready\n\n")
	// The server serves by now: a link that cannot be made is a line to run, not a failed install.
	if err := containers.AdminLink(ctx, dir, "", false, &link, &refusal); err != nil {
		screenLine(out, "Admin panel", "https://"+c.AdminHost())
		screenLine(out, "", fmt.Sprintf("The one-time link failed (%s). Run: pbh admin link", strings.TrimSpace(refusal.String()+" "+err.Error())))
	} else {
		first, _, _ := strings.Cut(link.String(), "\n")
		screenLine(out, "Admin panel", first)
		screenLine(out, "", "One-time link, valid for one hour.")
	}
	if c.Images.Console != "" {
		screenLine(out, "Console", "https://"+c.ConsoleHost())
	}
	if !databaseHere {
		screenLine(out, "Database", "Back it up yourself: pbh does not.")
	}
	if c.TLS == containers.TLSInternal { // only the CA certificate (public) is named, never the proxy's key
		screenLine(out, "CA certificate", containers.ProxyCAFile(dir))
		screenLine(out, "", "Every computer must trust it.")
	}
}

// lastLines end the screen, when the backups are set up and the node runs.
func lastLines(c containers.ServerConfig, ports string, out io.Writer) {
	if ports != "" {
		screenLine(out, "Ports to open", ports)
	}
	if c.Images.Console != "" {
		screenLine(out, "Add a computer", "In the console: Machines, Add machine")
	} else {
		screenLine(out, "Add a computer", "pb login --server https://"+c.APIHost())
	}
}

func screenLine(out io.Writer, label, value string) { fmt.Fprintf(out, "%-18s%s\n", label, value) }
