package tunnelrouterules

import "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

// NewTunnel is what a person chose for a new tunnel, with pb tunnel create or in a recipe. Access is empty when the
// policy's default decides.
type NewTunnel struct {
	Scheme     string // of the origin: http, https, h2c, unix, tcp or udp
	Access     string
	People     bool // a list of who may open it
	Subdomain  bool
	Domain     bool
	HostHeader string
}

// Problem is the first choice a tunnel of this kind cannot have, as the recipe file names it, and why; empty when all
// go together.
func (t NewTunnel) Problem() (choice, why string) {
	port := t.Scheme == "tcp" || t.Scheme == "udp"
	switch {
	case port && t.Subdomain:
		return "subdomain", "only a web app has a subdomain; a TCP or UDP tunnel is at its region's address and port"
	case port && t.Domain:
		return "domain", "only a web app has its own domain; a TCP or UDP tunnel is at its region's address and port"
	case t.Scheme == "udp" && t.People:
		return "allow", udpIsPublic
	case t.Scheme == "udp" && t.Access != "" && t.Access != "public":
		return "access", udpIsPublic
	case t.Scheme == "tcp" && t.People:
		return "allow", "only a web app has a list of people, because nobody signs in at a TCP tunnel; make it private and open it with `pb access tunnel <tunnel>`"
	case t.Scheme == "tcp" && t.Access == "team":
		return "access", "only a web app can be for the team; a TCP tunnel is public or private"
	case t.HostHeader != "" && (port || t.Scheme == "unix"):
		return "host_header", "only an http, https or h2c target takes a host header"
	case t.HostHeader != "" && !connectorprotocol.ValidOriginHostName(t.HostHeader):
		return "host_header", "a host header is a bare host name, such as app.example.com, without a port"
	}
	return "", ""
}

const udpIsPublic = "a UDP tunnel is public: anyone can send to its port. Limit the addresses with `pb tunnel ip-rules`"
