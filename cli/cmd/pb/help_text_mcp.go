package main

// mcpEncryptionNote says plainly which way in is end-to-end encrypted; every pb mcp page that names the ways in uses it.
const mcpEncryptionNote = `Agents reach a published server in two ways. An agent on a computer where pb is signed in runs
pb mcp connect: the connection is end-to-end encrypted and peer to peer where possible, and needs no
extra login. A cloud agent uses the server's HTTPS URL and signs in with OAuth; that path ends TLS at
Paperboat's edge, as browser previews do, so it is not end-to-end encrypted.`

var mcpHelpTexts = map[string]helpText{
	"pb mcp": {
		Long: `Publish an MCP server (Streamable HTTP) that runs on one of your machines, so agents can use it
without any public port, and connect to the servers published to you. A published server is a tunnel
underneath and counts as one tunnel toward your plan's tunnel limit. Access is private (only you) or
team (the team members given access), never public. pb mcp publish, list, stop and tools manage
servers; pb mcp connect opens one for a local agent.

` + mcpEncryptionNote,
		Example: `
  pb mcp publish docs --port 3000
  pb mcp list
  pb mcp connect docs`},
	"pb mcp publish": {
		Long: `Publish the MCP server that listens on this machine. The machine must be enrolled first (pb
pair). Give the server a name of 1 to 63 letters, digits, ".", "_" or "-", and its origin with --port
(a local TCP port) or --from (an origin URL: http, https, h2c or unix). --path is the server's
Streamable HTTP endpoint on that origin (default /mcp).

Access is private by default: only you. --team lets the members of the workspace's team you give
access use it. There is no public option. By default agents may call every tool; repeat --allow-tool
to allow only those tools. This machine checks every tools/call against the list before the server
sees it, and audits each one with who called, which server and tool, and whether it was allowed or
refused (never the arguments or the result).

` + mcpEncryptionNote + `

` + waitNote,
		Example: `
  pb mcp publish docs --port 3000
  pb mcp publish docs --port 3000 --path /mcp --team
  pb mcp publish db-tools --from http://127.0.0.1:8808 --allow-tool query --allow-tool schema --json`},
	"pb mcp list": {
		Long: `List the MCP servers you can use: those you published and those published to you through a team.
Each row shows the name, the machine it runs on, the access mode, its tool allowlist (all, or how many
tools are allowed) and the HTTPS URL a cloud agent uses. That URL ends TLS at Paperboat's edge and
needs OAuth; local agents use pb mcp connect instead. --limit sets the page size, --cursor continues a
page and --all lists every server.`,
		Example: `
  pb mcp list
  pb mcp list --all --json`},
	"pb mcp stop": {
		Long: `Stop publishing an MCP server, selected by name or ID. Agents lose access at once and the tunnel
underneath is deleted, which frees its place in your plan's tunnel limit. The server on your machine
keeps running. Only someone who may manage the server can stop it.

` + confirmNote + `

` + waitNote,
		Example: `
  pb mcp stop docs
  pb mcp stop docs --yes --json`},
	"pb mcp tools": {
		Long: `Show or change which tools agents may call on an MCP server, selected by name or ID. With no flag
the command shows the allowlist. --allow replaces it with exactly the tools named (repeat it for more);
--allow-all lets every tool through. The machine that runs the server enforces the list, so a change
applies to every agent, local or cloud. Only someone who may manage the server can change it.`,
		Example: `
  pb mcp tools docs
  pb mcp tools docs --allow search --allow fetch
  pb mcp tools docs --allow-all --json`},
	"pb mcp connect": {
		Long: `Open a local URL for an MCP server, selected by name or ID, and keep it open until Ctrl-C (exit
status 130). Point your agent's MCP client at the URL the command prints. The connection runs over the
end-to-end encrypted peer network with this computer's pb sign-in, so the agent needs no other login;
the server's tool allowlist and audit still apply. This is the local way in: it never goes through
Paperboat's edge.

--listen is an IP address with an optional port; the default 127.0.0.1:0 picks a free loopback port.
0.0.0.0 or a LAN address opens the URL to your network (with a warning). The machine that runs the
server must be online, and for a team machine you need its private_access grant.`,
		Example: `
  pb mcp connect docs
  pb mcp connect docs --listen 127.0.0.1:8808
  pb mcp connect docs --json`},
}
