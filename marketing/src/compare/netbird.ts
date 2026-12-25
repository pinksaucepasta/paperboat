import type { Product } from "../compare-data"
import { installCommand } from "../site"
import { cells } from "./shared"

/** Every page below was read on its live site in December 2026. */
const sources = {
  docker: "https://docs.netbird.io/get-started/install/docker",
  docs: "https://docs.netbird.io/",
  how: "https://docs.netbird.io/about-netbird/how-netbird-works",
  install: "https://docs.netbird.io/get-started/install",
  ssh: "https://docs.netbird.io/manage/peers/ssh",
  browser: "https://docs.netbird.io/manage/peers/browser-client",
  proxy: "https://docs.netbird.io/manage/reverse-proxy",
  expose: "https://docs.netbird.io/manage/reverse-proxy/expose-from-cli",
  proxyLogs: "https://docs.netbird.io/manage/reverse-proxy/access-logs",
  customDomains: "https://docs.netbird.io/manage/reverse-proxy/custom-domains",
  dns: "https://docs.netbird.io/manage/dns",
  setupKeys: "https://docs.netbird.io/manage/peers/register-machines-using-setup-keys",
  access: "https://docs.netbird.io/manage/access-control/manage-network-access",
  posture: "https://docs.netbird.io/manage/access-control/posture-checks",
  approve: "https://docs.netbird.io/manage/peers/approve-peers",
  stream: "https://docs.netbird.io/manage/activity/event-streaming",
  api: "https://docs.netbird.io/api/introduction",
  update: "https://docs.netbird.io/manage/peers/auto-update",
  plans: "https://docs.netbird.io/manage/settings/plans-and-billing",
  selfhosted: "https://docs.netbird.io/selfhosted/selfhosted-quickstart",
  networks: "https://docs.netbird.io/manage/networks",
  exit: "https://docs.netbird.io/use-cases/remote-access/exit-nodes",
  mcp: "https://docs.netbird.io/manage/mcp-server",
  repo: "https://github.com/netbirdio/netbird",
  pricing: "https://netbird.io/pricing",
}

export const netbird: Product = {
  slug: "netbird",
  label: "NetBird",
  tagline: "Files, encrypted secrets and terminals that survive a dropped connection.",
  description:
    "Paperboat vs NetBird: a WireGuard network you can self-host, or the terminals, files and tunnels on top.",
  verdict:
    "NetBird is an open-source WireGuard network with built-in SSH, a browser client and a reverse proxy, and you can run all of it yourself; Paperboat adds terminals that keep running, files, secrets and tunnels on top of private access. The two run side by side on the same machines.",
  pickThem: [
    "You need a full network for every app: DNS zones, exit nodes, and iOS and router clients.",
    "You want zero-trust controls: posture checks, device approvals, and MDM or EDR integrations.",
    "You want SSH tied to your identity provider, with each group mapped to local users.",
  ],
  pickUs: [
    "You want terminals that keep running when you disconnect, with the output you missed.",
    "You send files, share secrets and open tunnels from the same tool you log in with.",
    "You want public links with a request inspector and replay, on every plan.",
    "You want one command to bring a new machine in, set up and ready.",
  ],
  glance: [
    {
      label: "Private network",
      them: { text: "Yes, a WireGuard mesh", source: sources.how },
      us: "Yes, encrypted end to end",
    },
    {
      label: "SSH",
      them: { text: "Built-in server, OpenSSH clients only", source: sources.ssh },
      us: "pb ssh, scp, sftp, rsync and plain ssh",
    },
    {
      label: "Terminal that keeps running",
      them: { text: "No", source: sources.ssh },
      us: "Yes, sessions keep running on the machine",
    },
    {
      label: "Browser terminal",
      them: { text: "Yes, SSH, RDP and VNC from the dashboard", source: sources.browser },
      us: "Yes, in the web console",
    },
    {
      label: "Public links",
      them: { text: "Reverse proxy and netbird expose, in beta", source: sources.proxy },
      us: "pb 3000, public, just you, or your team",
    },
    {
      label: "Send files",
      them: { text: "SFTP and SCP only", source: sources.ssh },
      us: "pb send, resumes, an Inbox on each machine",
    },
    { label: "Encrypted env variables", them: { text: "No", source: sources.docs }, us: "Yes, end-to-end encrypted" },
    {
      label: "Run it yourself",
      them: { text: "Yes, the whole control plane", source: sources.selfhosted },
      us: "Your own region: tunnels and relay",
    },
    {
      label: "Platforms",
      them: { text: "Linux, macOS, Windows, iOS, Android and more", source: sources.install },
      us: "Linux, macOS and Windows; an early Android app",
    },
    {
      label: "Pricing",
      them: { text: "Free for 5 users; €6 or €12 per user a month", source: sources.pricing },
      us: "Free $0; Pro $8; Team $15 per seat",
    },
  ],
  gains: [
    {
      title: "Terminals that keep running",
      body: "Sessions stay on the machine when you disconnect, and reconnecting replays what you missed. Recordings and live sharing work on every plan.",
    },
    {
      title: "Files and secrets built in",
      body: "pb send moves files and folders, resumes, and lands them in an Inbox on each machine. ENV delivers end-to-end encrypted variables to terminals, scripts and VS Code.",
    },
    {
      title: "Tunnels you can inspect",
      body: "One command gives a public link to a port. The inspector shows requests and replays them, in pb and in the console.",
    },
    {
      title: "Tunnels and your own domains",
      body: "Permanent names, your domains on every plan, and HTTP/1–3, gRPC, TLS passthrough, TCP and UDP.",
    },
    {
      title: "New machines in one command",
      body: "A recipe sets up access, secrets, config and tunnels on any number of machines. Config sync pulls settings from your Git repository.",
    },
  ],
  theyWin: [
    {
      title: "A complete network",
      body: "NetBird routes traffic to external networks, runs DNS zones, and has clients for iOS, Android, routers and NAS devices. Paperboat reaches a machine's whole network over TCP and UDP. Its Android app is early, and it has no iOS app yet.",
      source: sources.repo,
    },
    {
      title: "Zero-trust device controls",
      body: "Posture checks look at client version, location, network range, OS and running processes. Device approvals and MDM or EDR integrations come with Business.",
      source: sources.posture,
    },
    {
      title: "SSH that follows your identity",
      body: "NetBird SSH signs you in with your identity provider and maps each user group to the local accounts it may use. It also forwards ports and opens RDP and VNC in the browser.",
      source: sources.ssh,
    },
  ],
  together:
    "Keep NetBird as the network and add Paperboat for the work on top of it. Paperboat works next to any VPN, so machines on a NetBird network can be paired with Paperboat too.",
  cells: cells(sources, {
    terminal_persistent: ["No", "ssh"],
    terminal_replay: ["No", "ssh"],
    terminal_browser: ["Yes, SSH, RDP and VNC from the dashboard", "browser"],
    terminal_share: ["No", "ssh"],
    terminal_record: ["No", "ssh"],
    terminal_paste: ["No", "ssh"],
    exec: ["Yes, netbird ssh with a command", "ssh"],
    ssh_keys: ["Yes, your identity provider signs you in", "ssh"],
    ssh_tools: ["ssh, scp and sftp, OpenSSH clients only", "ssh"],
    ssh_vscode: ["Not documented", "ssh"],
    files_send: ["Only SFTP and SCP over SSH", "ssh"],
    files_inbox: ["No", "docs"],
    files_large: ["Through SFTP and SCP", "ssh"],
    env_secrets: ["No", "docs"],
    env_where: ["n/a"],
    config_sync: ["No", "docs"],
    tunnel_quick: ["Yes, netbird expose, in beta", "expose"],
    tunnel_inspect: ["Access logs, no request replay", "proxyLogs"],
    tunnel_private: ["Yes, NetBird-only, SSO, password or PIN", "proxy"],
    tunnel_permanent: ["Yes, dashboard services keep their domain", "proxy"],
    tunnel_domains: ["Yes, your domain with a wildcard CNAME", "customDomains"],
    tunnel_protocols: ["HTTP/2, WebSocket, gRPC, TCP, UDP, TLS", "proxy"],
    tunnel_dns: ["Yes, one wildcard CNAME, certificates issued", "customDomains"],
    private_network: ["Yes, a WireGuard mesh", "how"],
    private_names: ["A DNS name per peer", "dns"],
    network_subnet: ["Yes, through routing peers", "networks"],
    network_exit: ["Yes, for every app", "exit"],
    no_client: ["No, each machine runs the NetBird client", "install"],
    // 752646a: client/Dockerfile-rootless (NB_DISABLE_DNS), client/internal/dns/server.go:459 (no DNS in netstack mode)
    containers: ["Needs NET_ADMIN; the rootless image reaches peers only through a SOCKS proxy, without DNS", "docker"],
    setup_one_line: ["A setup key per machine, groups assigned", "setupKeys"],
    encryption_native: ["End to end (WireGuard)", "how"],
    encryption_public: ["TLS ends at the proxy, or passes through", "proxy"],
    teams: ["Yes, users, groups, owner, admin and billing roles", "plans"],
    sso: ["Social SSO on Free, SCIM from Team", "pricing"],
    audit_log: ["Yes, audit events from Team", "pricing"],
    audit_stream: ["Yes, to SIEM and S3, on Business", "stream"],
    record_archive: ["No", "ssh"],
    machine_approval: ["Yes, on Business", "approve"],
    access_rules: ["Yes, groups, policies and posture checks", "access"],
    api_tokens: ["Yes, access tokens and service users", "api"],
    selfhost: ["Yes, the whole control plane, open source", "selfhosted"],
    outage: ["Not documented", "how"],
    updates: ["Optional; asks first, or installs by itself if forced", "update"],
    automation: ["REST API, setup keys, Terraform provider", "repo"],
    mcp: ["Yes, to manage the network", "mcp"],
    platforms: ["Linux, macOS, Windows, iOS, Android and more", "install"],
    pricing_model: ["Per active user, €6 or €12 a month", "pricing"],
    free_tier: ["5 users and 100 machines, SSH included", "pricing"],
  }),
  pricing: {
    lines: [
      "Free: €0, up to 5 users and 100 machines",
      "Team: €6 per user a month, adds SCIM and audit events",
      "Business: €12 per user a month, adds device approvals, posture checks, event streaming",
      "Team and Business include 100 machines plus 10 per user; extra machines €0.50 a month",
      "Enterprise: custom; self-hosted paid features need a commercial license",
    ],
    source: sources.pricing,
  },
  switching: [
    {
      text: "Install Paperboat on one machine and sign in. NetBird keeps running, so nothing stops while you try it.",
      code: installCommand,
    },
    {
      text: "Pair the machines you reach over NetBird today. Use pb ssh or the generated SSH host names instead of NetBird addresses.",
    },
    { text: "Move shared secrets into ENV and keep your settings in a Git repository for config sync." },
    {
      text: "Replace reverse proxy services and netbird expose with tunnels, and point your domain at them with two CNAMEs.",
    },
    { text: "Remove the NetBird client from machines that no longer need the network." },
  ],
  faq: [
    {
      q: "Can I self-host Paperboat like NetBird?",
      a: "In part. You can run your own region, which carries your tunnels and relayed traffic, on every plan. There is no installer for the server and console yet. Their code is public under AGPL-3.0, except the server/ee folder (single sign-on, directory sync, our billing, audit log sending), which has a commercial licence.",
    },
    {
      q: "Does Paperboat replace my NetBird network?",
      a: "For many uses. Your machines reach each other's ports over TCP and UDP, a machine can publish its whole network, and it can be the exit node for browsers and apps that use a proxy. Keep NetBird if you need DNS zones, or an exit node for every app on a computer.",
    },
    {
      q: "Can I reach my machines from a phone?",
      a: "Yes. Paperboat has an early Android app, and its web console opens terminals in a browser on an iPhone or iPad. NetBird has iOS and Android clients.",
    },
    {
      q: "Does NetBird keep a terminal alive when I disconnect?",
      a: "NetBird's documentation describes no persistent sessions, so a dropped connection ends the SSH session. Paperboat sessions keep running on the machine and replay what you missed.",
    },
    {
      q: "Is NetBird's reverse proxy ready for production?",
      a: "NetBird labels it beta in its documentation. Paperboat tunnels, with inspector and replay, are on every plan.",
    },
  ],
}
