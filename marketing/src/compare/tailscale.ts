import type { Product } from "../compare-data"
import { cells } from "./shared"

// Every claim below was read on these pages. "No" means the page describes no such feature.
const sources = {
  userspace: "https://tailscale.com/docs/concepts/userspace-networking",
  ssh: "https://tailscale.com/docs/features/tailscale-ssh",
  console: "https://tailscale.com/docs/features/tailscale-ssh/tailscale-ssh-console",
  recorder: "https://tailscale.com/docs/features/tsrecorder",
  pam: "https://tailscale.com/docs/privileged-access-management/what-is-tailscale-pam",
  pamS3: "https://tailscale.com/docs/privileged-access-management/how-to/session-recordings-s3",
  taildrop: "https://tailscale.com/docs/features/taildrop",
  funnel: "https://tailscale.com/docs/features/tailscale-funnel",
  serve: "https://tailscale.com/docs/features/tailscale-serve",
  policy: "https://tailscale.com/docs/reference/syntax/policy-file",
  keys: "https://tailscale.com/docs/features/access-control/auth-keys",
  api: "https://tailscale.com/docs/reference/tailscale-api",
  cli: "https://tailscale.com/docs/reference/tailscale-cli",
  peer: "https://tailscale.com/docs/features/peer-relay",
  derp: "https://tailscale.com/docs/reference/derp-servers/custom-derp-servers",
  outage: "https://tailscale.com/docs/reference/coordination-server-down",
  subnet: "https://tailscale.com/docs/features/subnet-routers",
  exit: "https://tailscale.com/docs/features/exit-nodes",
  ai: "https://tailscale.com/docs/develop-with-ai",
  download: "https://tailscale.com/download",
  pricing: "https://tailscale.com/pricing",
}

export const tailscale: Product = {
  slug: "tailscale",
  label: "Tailscale",
  tagline: "Terminals that are still running when you come back, and secrets on every machine.",
  description:
    "Tailscale connects your devices. Paperboat adds terminals that keep running, tunnels, files and secrets.",
  verdict:
    "Tailscale connects your devices into one private network and leaves the work to the tools you run on it. Paperboat is that work: terminals that keep running, files, secrets and tunnels, and it runs next to Tailscale.",
  pickThem: [
    "You need iPhones and iPads on the network: Tailscale has an iOS app.",
    "You need a network adapter: ping, every protocol, and an exit node for every app on a computer.",
    "You want SSH that asks people to sign in again before sensitive hosts.",
    "You want company sign-in on every hosted plan, or free hosted use for up to 6 users.",
  ],
  pickUs: [
    "You want terminals that keep running and show what you missed when you reconnect.",
    "You want tunnels on your own domain, with sign-in and a request inspector.",
    "You want private access, subnets and an exit node with no network adapter to install on a computer.",
    "You want secrets, config, files and recordings handled for you on every machine.",
  ],
  glance: [
    {
      label: "Terminal after a dropped connection",
      them: { text: "A standard SSH session; no replay", source: sources.ssh },
      us: "Keeps running, replays what you missed",
    },
    {
      label: "Subnets and exit node",
      them: { text: "Yes, subnet routers and exit nodes", source: sources.subnet },
      us: "Yes; on a computer the exit node serves programs using the system proxy",
    },
    {
      label: "Session recording",
      them: { text: "Tailscale PAM (beta); tsrecorder is deprecated", source: sources.recorder },
      us: "Every plan, encrypted on the machine",
    },
    {
      label: "Send files",
      them: { text: "Taildrop, between your own devices (alpha)", source: sources.taildrop },
      us: "pb send, files and folders, to an Inbox",
    },
    {
      label: "Encrypted environment variables",
      them: { text: "No", source: sources.pricing },
      us: "Yes, end-to-end encrypted",
    },
    {
      label: "Public link to a port",
      them: { text: "Funnel, one command (beta)", source: sources.funnel },
      us: "Yes, with sign-in, request inspector and replay",
    },
    {
      label: "Your own domain on a public link",
      them: { text: "No, ts.net names only", source: sources.funnel },
      us: "Yes, on every plan",
    },
    {
      label: "Operating systems",
      them: { text: "Linux, macOS, Windows, iOS, Android", source: sources.download },
      us: "Linux, macOS and Windows; an Android app",
    },
    {
      label: "Run relays yourself",
      them: { text: "Peer relays; custom DERP servers in alpha", source: sources.peer },
      us: "All of Paperboat, free, or only your own relay and edge",
    },
    {
      label: "Price",
      them: { text: "Free for personal use; $8 or $18 per user a month", source: sources.pricing },
      us: "Free; Pro $8 a month; Team $15 per seat",
    },
  ],
  gains: [
    {
      title: "Terminals that outlive the connection",
      body: "A session keeps running on the machine, replays what you missed when you reconnect, and can be shared live by invite.",
    },
    {
      title: "Secrets and config on every machine",
      body: "ENV delivers end-to-end encrypted variables to terminals, commands and scripts. Config sync applies settings from your own Git repository.",
    },
    {
      title: "Tunnels on your own domains",
      body: "Tunnels use your domain on every plan, with sign-in, HTTP/1–3, gRPC, TLS passthrough and a request inspector. TCP and UDP get an address and port of their own.",
    },
    {
      title: "Recordings on every plan",
      body: "Record any terminal or pb exec session, kept encrypted on the machine. On Team, recordings are archived to your own S3 bucket by rule.",
    },
    {
      title: "Files that land in an Inbox",
      body: "pb send moves files and folders to any machine, resumes after a drop, and puts them in that machine's Inbox.",
    },
    {
      title: "New machines ready in one command",
      body: "A recipe sets up access, secrets, config and tunnels on any number of machines at once.",
    },
  ],
  theyWin: [
    {
      title: "Phones and tablets",
      body: "Tailscale has iOS and Android apps, and Taildrop and auth keys work on mobile. On iPhone and iPad, Paperboat is the web console.",
      source: sources.download,
    },
    {
      title: "A network adapter",
      body: "Every protocol travels, ping included, and an exit node carries every app on a computer. Paperboat adds no adapter there: no ping, and its exit node serves programs using the system proxy, so UDP calls and games go out directly.",
      source: sources.exit,
    },
    {
      title: "SSH check mode",
      body: "An SSH rule can ask people to sign in again before a sensitive host.",
      source: sources.ssh,
    },
    {
      title: "Single sign-on on every plan",
      body: "SSO with any identity provider is included on all plans, and SCIM from Standard. On our cloud both come with Team, and SAML is a paid add-on; a self-hosted server signs in with your OpenID Connect provider for free.",
      source: sources.pricing,
    },
  ],
  together:
    "Many people run both. Keep Tailscale for the network: iPhones, and exit nodes that carry every app. Use Paperboat on the machines you work on, for terminals that keep running, tunnels, files and secrets. Paperboat adds no network adapter, so the two don't conflict.",
  cells: cells(sources, {
    terminal_persistent: ["No, a standard SSH session", "ssh"],
    terminal_replay: ["No", "ssh"],
    terminal_browser: ["Yes, SSH Console for admins, in beta", "console"],
    terminal_share: ["No", "ssh"],
    terminal_record: ["Tailscale PAM (beta); tsrecorder is deprecated", "recorder"],
    terminal_paste: ["No", "ssh"],
    exec: ["Through ssh", "ssh"],
    ssh_keys: ["Yes, Tailscale SSH on Linux and macOS", "ssh"],
    ssh_tools: ["Yes, ssh, scp and sftp", "ssh"],
    ssh_vscode: ["As ordinary SSH to a host name", "ssh"],
    files_send: ["Yes, Taildrop between your own devices (alpha)", "taildrop"],
    files_inbox: ["No, files go to Downloads or file get", "taildrop"],
    files_large: ["Files; transfers resume for about an hour", "taildrop"],
    env_secrets: ["No", "pricing"],
    env_where: ["n/a"],
    config_sync: ["No", "pricing"],
    tunnel_quick: ["Yes, Funnel, one command (beta)", "funnel"],
    tunnel_inspect: ["No", "funnel"],
    tunnel_private: ["Yes, Serve, to your tailnet", "serve"],
    tunnel_permanent: ["A ts.net name for each device", "funnel"],
    tunnel_domains: ["No, ts.net names only", "funnel"],
    tunnel_protocols: ["TLS on ports 443, 8443 and 10000", "funnel"],
    tunnel_dns: ["n/a, ts.net names only", "funnel"],
    private_network: ["Yes, peer-to-peer, with subnet routers", "pricing"],
    private_names: ["An HTTPS name per device, through Serve", "serve"],
    network_subnet: ["Yes, subnet routers, on every plan", "subnet"],
    network_exit: ["Yes, for every app, on every plan", "exit"],
    no_client: ["No, each device runs the Tailscale app", "download"],
    // 1.107: cmd/containerboot/settings.go:111 (TS_USERSPACE defaults to true) and 259-272 (what it then refuses)
    containers: ["Yes; without a TUN device, programs reach peers through a SOCKS5 or HTTP proxy", "userspace"],
    setup_one_line: ["Auth keys join devices; the rest is yours", "keys"],
    encryption_native: ["End to end with WireGuard", "ssh"],
    encryption_public: ["TLS ends on your device", "funnel"],
    teams: ["Basic roles on all plans, more from Standard", "pricing"],
    sso: ["SSO on all plans; SCIM from Standard", "pricing"],
    audit_log: ["Configuration audit logs on every plan", "pricing"],
    audit_stream: ["Log streaming on Premium", "pricing"],
    record_archive: ["PAM recordings to your S3, beta, Premium", "pamS3"],
    machine_approval: ["Yes, device approval on every plan", "pricing"],
    access_rules: ["Yes, grants, ACLs, groups and tags", "policy"],
    api_tokens: ["Yes, API access tokens and OAuth apps", "api"],
    selfhost: ["Peer relays; custom DERP servers (alpha)", "peer"],
    outage: ["Mostly, until device keys expire", "outage"],
    updates: ["No, an upgrade ends Tailscale SSH sessions", "ssh"],
    automation: ["Yes, a CLI with --json, and an API", "cli"],
    mcp: ["For its docs only", "ai"],
    platforms: ["Linux, macOS, Windows, iOS, Android", "download"],
    pricing_model: ["Per user: $8 or $18 a month", "pricing"],
    free_tier: ["Personal: 6 users, non-commercial use", "pricing"],
  }),
  pricing: {
    lines: [
      "Personal: free, up to 6 users, unlimited devices",
      "Standard: $8 per user a month",
      "Premium: $18 per user a month",
      "Enterprise: custom pricing",
    ],
    source: sources.pricing,
  },
  switching: [
    {
      text: "Install Paperboat on each machine with the one-command installer and sign in. Tailscale can stay where it is.",
    },
    {
      text: "Open a Paperboat terminal for work that must outlast the connection, and use pb ssh or the generated SSH host names where you used tailnet addresses.",
    },
    {
      text: "Replace Funnel links with a tunnel, and add your own domain if you like.",
      code: "pb 3000",
    },
    {
      text: "Move what you send with Taildrop to the machines' Inboxes, and put shared variables in ENV.",
    },
    {
      text: "Publish the LAN hosts or subnets you use with pb service publish, and offer an exit node with pb exit offer. Remove Tailscale from a machine only when nothing depends on it.",
    },
  ],
  faq: [
    {
      q: "Can I use Paperboat and Tailscale together?",
      a: "Yes. Paperboat uses its own private names and adds no network adapter, so it runs next to Tailscale or any other VPN.",
    },
    {
      q: "Is Paperboat a replacement for my Tailscale network?",
      a: "For reaching your machines and their networks, often yes: every port by name, subnets, an exit node and access rules. Keep Tailscale if you need a network adapter or an iOS app.",
    },
    {
      q: "Is Paperboat end-to-end encrypted like WireGuard?",
      a: "Yes, between your own machines, and direct when the network allows. Public links end TLS at Paperboat's edge, or pass through to your machine.",
    },
    {
      q: "What about session recording?",
      a: "Tailscale's tsrecorder is deprecated in favour of Tailscale PAM, which is in beta. Paperboat records on every plan, and Team archives recordings to your own S3 bucket.",
    },
    {
      q: "Do I need Paperboat if I use Tailscale SSH?",
      a: "Tailscale SSH handles keys and access. If you also want sessions that survive a dropped connection, Paperboat adds them.",
    },
  ],
}
