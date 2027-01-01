// Package terminalprotocol owns terminal transport negotiation names shared by hosts, clients and edges.
package terminalprotocol

import "strings"

// AgentAttachmentPrefix starts the attachment ID of an AI agent (pb mcp). Attachment IDs already reach the host, the
// server and the console's people list, so the prefix says everywhere that an agent is attached, with no field of its own.
const AgentAttachmentPrefix = "agent_"

// AgentAttachment reports an AI agent's attachment. It is no person's window: it never sets the terminal's size, never
// paces its output and never counts as the window someone is typing in. The ID is the client's own choice and gives no
// rights; it only takes these away.
func AgentAttachment(attachmentID string) bool {
	return strings.HasPrefix(attachmentID, AgentAttachmentPrefix)
}

const (
	TerminalSubprotocol = "paperboat.terminal.v1"
	BrowserSubprotocol  = "paperboat.browser-terminal.e2ee.v1"
	BrowserTicketPrefix = "pb-ticket."
)

// BrowserFileEnvelope is the first byte of a browser-to-edge WebSocket message whose TLS record carries a
// FILE transfer request, in place of 0x00. The edge cannot read the end-to-end encrypted stream, so this
// marker is how it counts and paces uploads apart from typing. The edge strips it; the machine never sees
// it.
const BrowserFileEnvelope byte = 0x03
