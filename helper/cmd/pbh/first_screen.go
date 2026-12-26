package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

// firstScreen ends the first install: how to get in, and what to do next.
func firstScreen(ctx context.Context, dir string, c containers.ServerConfig, databaseHere bool, out io.Writer) {
	var made, refusal bytes.Buffer
	steps.Last(out)
	fmt.Fprint(out, "\n"+heading(out, "Paperboat is ready")+"\n\n")
	// The server serves by now: a link that cannot be made is a line to run, not a failed install.
	if err := containers.AdminLink(ctx, dir, "", false, &made, &refusal); err != nil {
		screenLine(out, "Admin panel", link(out, "https://"+c.AdminHost()))
		why := strings.TrimSpace(refusal.String())
		if why == "" || debug {
			why = strings.TrimSpace(why + " " + err.Error())
		}
		screenLine(out, "", fmt.Sprintf("The one-time link failed (%s). Run: pbh admin link", why))
	} else {
		first, _, _ := strings.Cut(made.String(), "\n")
		screenLine(out, "Admin panel", link(out, first))
		screenLine(out, "", dim(out, "One-time link, valid for one hour."))
	}
	if c.Images.Console != "" {
		screenLine(out, "Console", link(out, "https://"+c.ConsoleHost()))
	}
	if !databaseHere {
		screenLine(out, "Database", "Back it up yourself: pbh does not.")
	}
	if c.TLS == containers.TLSInternal { // only the CA certificate (public) is named, never the proxy's key
		screenLine(out, "CA certificate", containers.ProxyCAFile(dir))
		screenLine(out, "", dim(out, "Every computer must trust it."))
	}
}

// lastLines end the screen, when the backups are set up and the node runs.
func lastLines(c containers.ServerConfig, ports string, out io.Writer) {
	fmt.Fprint(out, ports)
	if c.Images.Console != "" {
		screenLine(out, "Add a computer", "In the console: Machines, Add machine")
	} else {
		screenLine(out, "Add a computer", "pb login --server https://"+c.APIHost())
	}
}

// heading, link and dim are the menus' looks for the last screen; what goes to a file or a pipe stays plain text.
func heading(out io.Writer, text string) string {
	return selector.Styled(steps.Under(out), selector.TitleStyle(context.Background()), text)
}

func link(out io.Writer, text string) string {
	return selector.Styled(steps.Under(out), selector.AccentStyle(context.Background()), text)
}

func dim(out io.Writer, text string) string {
	return selector.Styled(steps.Under(out), selector.HelpStyle(context.Background()), text)
}

func screenLine(out io.Writer, label, value string) { fmt.Fprintf(out, "%-18s%s\n", label, value) }
