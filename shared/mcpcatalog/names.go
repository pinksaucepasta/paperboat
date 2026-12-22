package mcpcatalog

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// namesWait bounds the lookups of one approval question: a slow answer must not hold the question back.
const namesWait = 10 * time.Second

// Names tells a person what an approval question is about: the kind of thing and the name it has in Paperboat, looked
// up now, whether the agent gave a name or an ID. Everything the agent or a machine chose is quoted, so it cannot read
// as part of the sentence.
type Names struct {
	ctx context.Context
	c   *Caller
}

// called names one thing. The ID is added when that is what the agent gave: it tells two things of one name apart.
func called(kind, ref, id, name string, err error) string {
	if err != nil || name == "" {
		return "a " + kind + " whose name could not be found (the agent gave " + strconv.Quote(ref) + ")"
	}
	out := "the " + kind + " " + strconv.Quote(name)
	if ref == id && id != name {
		out += " (" + id + ")"
	}
	return out
}

// Machine names the machine ref, a name or an ID.
func (n Names) Machine(ref string) string {
	m, err := n.c.machine(n.ctx, ref)
	return called("machine", ref, text(m, "id"), text(m, "alias"), err)
}

func (n Names) tunnel(ref string) string {
	t, err := n.c.tunnel(n.ctx, ref)
	return called("tunnel", ref, text(t, "id"), text(t, "name"), err)
}

func (n Names) team(ref string) string {
	var team row
	err := reference("team", ref)
	if err == nil {
		err = n.c.get(n.ctx, &team, nil, "teams", ref)
	}
	return called("team", ref, ref, text(team, "display_name"), err)
}

func (n Names) session(in sessionInput) string {
	machine, err := n.c.machine(n.ctx, in.Machine)
	where := " on " + called("machine", in.Machine, text(machine, "id"), text(machine, "alias"), err)
	var session row
	if err == nil {
		var all []row
		if all, err = n.c.sessions(n.ctx, text(machine, "id"), ""); err == nil {
			session, err = openSession(all, in.Session)
		}
	}
	return called("terminal session", in.Session, text(session, "id"), text(session, "name"), err) + where
}

// link names a tunnel, or one route of it, or a preview.
func (n Names) link(in linkInput) string {
	tunnel, err := n.c.tunnel(n.ctx, in.Link)
	if err == nil {
		out := called("tunnel", in.Link, text(tunnel, "id"), text(tunnel, "name"), nil)
		if in.Route != "" {
			out = n.route(text(tunnel, "id"), in.Route) + " of " + out
		}
		return out
	}
	var missing notFound
	if !errors.As(err, &missing) {
		return called("tunnel or preview", in.Link, "", "", err)
	}
	preview, err := n.c.preview(n.ctx, in.Link)
	if err != nil {
		return called("tunnel or preview", in.Link, "", "", err)
	}
	// A preview has no name of its own: its address, what it shows and where that runs say which one it is.
	out := called("preview", in.Link, text(preview, "id"), strings.TrimPrefix(text(preview, "endpoint"), "https://"), nil)
	if target := text(sub(preview, "target"), "address"); target != "" {
		out += " of " + strconv.Quote(target)
		if owner := text(preview, "owner_machine_id"); owner != "" {
			machine, err := n.c.machine(n.ctx, owner)
			if name := text(machine, "alias"); err == nil && name != "" {
				out += " on the machine " + strconv.Quote(name)
			} else {
				out += " on a machine whose name could not be found (" + strconv.Quote(owner) + ")"
			}
		}
	}
	return out
}

func (n Names) route(tunnel, ref string) string {
	routes, err := n.c.routes(n.ctx, tunnel)
	for _, r := range routes {
		if text(r, "id") == ref || text(r, "name") == ref {
			return called("route", ref, text(r, "id"), text(r, "name"), err)
		}
	}
	return called("route", ref, "", "", err)
}

// preview reads one preview by its ID.
func (c *Caller) preview(ctx context.Context, id string) (row, error) {
	if err := reference("preview", id); err != nil {
		return nil, err
	}
	answer, err := c.API(ctx, c.Workspace, Request{Method: http.MethodGet, Path: Path("previews", id)})
	if err != nil {
		return nil, err
	}
	return decodeRow(answer)
}
