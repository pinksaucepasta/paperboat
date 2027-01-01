import type { Product } from "../compare-data"
import { cells } from "./shared"

// Every claim below was read on these pages. "No" means the page describes no such feature.
const sources = {
  ssh: "https://man.openbsd.org/ssh",
  config: "https://man.openbsd.org/ssh_config",
  sshd: "https://man.openbsd.org/sshd_config",
  scp: "https://man.openbsd.org/scp",
  keygen: "https://man.openbsd.org/ssh-keygen",
  openssh: "https://www.openssh.org/",
  portable: "https://www.openssh.org/portable.html",
  windows: "https://learn.microsoft.com/en-us/windows-server/administration/openssh/openssh-overview",
  vscode: "https://code.visualstudio.com/docs/remote/ssh",
  tmux: "https://man.openbsd.org/tmux",
  mosh: "https://mosh.org/",
  rsync: "https://download.samba.org/pub/rsync/rsync.1",
  sops: "https://getsops.io/",
  asciinema: "https://asciinema.org/",
  asciinemaServer: "https://docs.asciinema.org/manual/server/self-hosting/",
  upterm: "https://github.com/owenthereal/upterm",
  frp: "https://github.com/fatedier/frp",
}

const c = cells(sources, {
  terminal_persistent: ["Yes, with tmux", "tmux"],
  terminal_replay: ["Yes, tmux scrollback", "tmux"],
  terminal_browser: ["No", "ssh"],
  terminal_share: ["Yes, with tmux or upterm", "upterm"],
  terminal_record: ["Yes, with asciinema", "asciinema"],
  terminal_paste: ["No", "tmux"],
  exec: ["Yes, ssh host command", "ssh"],
  ssh_keys: ["You place keys on every host", "sshd"],
  ssh_tools: ["Yes, ssh, scp, sftp and rsync", "scp"],
  ssh_vscode: ["Yes, through your ssh config file", "vscode"],
  files_send: ["Yes, scp, sftp or rsync", "scp"],
  files_inbox: ["No", "scp"],
  files_large: ["Yes; rsync --partial keeps unfinished files", "rsync"],
  env_secrets: ["With sops; you wire up delivery", "sops"],
  env_where: ["Wherever your scripts decrypt them", "sops"],
  config_sync: ["A dotfiles repo and your own scripts"],
  tunnel_quick: ["With ssh -R or frp on your server", "ssh"],
  tunnel_inspect: ["No", "frp"],
  tunnel_private: ["Yes, frp private proxies or ssh -L", "frp"],
  tunnel_permanent: ["Yes, frp or rathole on your server", "frp"],
  tunnel_domains: ["Yes, frp custom domains and subdomains", "frp"],
  tunnel_protocols: ["TCP, UDP, HTTP and HTTPS with frp", "frp"],
  tunnel_dns: ["You add DNS records and certificates", "frp"],
  private_network: ["ssh -L and -J, host by host", "ssh"],
  private_names: ["No; host and port by hand", "ssh"],
  network_subnet: ["With ssh -w tunnels, set up by hand", "ssh"],
  network_exit: ["ssh -D, for apps that use SOCKS", "ssh"],
  no_client: ["Yes, plain ssh, with a reachable port", "ssh"],
  containers: ["Yes, plain sshd, with a reachable port", "sshd"],
  setup_one_line: ["Your own scripts"],
  encryption_native: ["Yes, SSH, also through a jump host", "config"],
  encryption_public: ["Yours to set up, for example frp TLS", "frp"],
  teams: ["Unix accounts and keys on each host", "sshd"],
  sso: ["No; sshd uses keys or certificates", "keygen"],
  audit_log: ["sshd writes logs; you collect them", "sshd"],
  audit_stream: ["Your own syslog forwarding", "sshd"],
  record_archive: ["Yes, asciinema server you host", "asciinemaServer"],
  machine_approval: ["No; you add each key yourself", "sshd"],
  access_rules: ["sshd_config: AllowUsers, ForceCommand", "sshd"],
  api_tokens: ["No", "sshd"],
  selfhost: ["All of it; you run every part", "openssh"],
  outage: ["Yes, no vendor service in the path"],
  updates: ["You patch each host yourself"],
  automation: ["Yes, ssh in scripts, with exit codes", "ssh"],
  mcp: ["No", "openssh"],
  platforms: ["Unix-like OSes; an optional feature on Windows", "windows"],
  pricing_model: ["Free software; you pay for servers", "openssh"],
  free_tier: ["Free and open source", "openssh"],
})

export const diy: Product = {
  slug: "diy",
  label: "DIY",
  tagline: "Replace ssh, tmux, frp, sops and your scripts with one install.",
  description:
    "Paperboat vs a DIY stack of ssh, tmux, frp and scripts: what you build yourself and what one install covers.",
  verdict:
    "A DIY stack is plain ssh through a jump host, tmux or mosh for sessions, scp and rsync for files, sops for secrets and frp for tunnels, each part chosen and run by you. Paperboat covers the same jobs in one install, and your ssh tools keep working with it.",
  pickThem: [
    "You want to choose, change and patch every part yourself.",
    "Your stack already works and someone enjoys maintaining it.",
    "You need little more than ssh, and your hosts already accept it.",
    "You want mosh, which echoes your typing locally on slow links.",
  ],
  pickUs: [
    "You want sessions, files, secrets and tunnels without wiring tools together.",
    "You would rather not patch a jump host or place keys on every machine.",
    "You want recordings, roles and an audit log without building them.",
    "You want it on your own servers too, installed and updated by one tool.",
  ],
  glance: [
    {
      label: "Keeps running when you disconnect",
      them: c.terminal_persistent,
      us: "Yes, sessions keep running on the machine",
    },
    { label: "Shows the output you missed", them: c.terminal_replay, us: "Yes, replays what you missed on reconnect" },
    {
      label: "Record and replay sessions",
      them: c.terminal_record,
      us: "Yes, on every plan, encrypted on the machine",
    },
    { label: "Keys handled for you", them: c.ssh_keys, us: "Yes, keys and host trust handled" },
    { label: "End-to-end encrypted variables", them: c.env_secrets, us: "Yes, end-to-end encrypted" },
    { label: "Public link in one command", them: c.tunnel_quick, us: "Yes, pb 3000" },
    { label: "Permanent addresses", them: c.tunnel_permanent, us: "Yes, names that stay" },
    {
      label: "Set up any number of machines in one command",
      them: c.setup_one_line,
      us: "Yes, recipes: access, secrets, config, tunnels",
    },
    { label: "Audit log", them: c.audit_log, us: "On every plan, kept 30 days to a year" },
    { label: "How you pay", them: c.pricing_model, us: "By bandwidth through our servers; Team per seat" },
  ],
  gains: [
    {
      title: "One install, not six tools",
      body: "Sessions, files, secrets, tunnels and recordings come with the same pb command. There is nothing to wire together or keep in step.",
    },
    {
      title: "Keys and host trust handled",
      body: "You stop placing keys on every host and editing ssh config files. Plain ssh, scp and rsync keep working through generated host names.",
    },
    {
      title: "Terminals that replay on reconnect",
      body: "Sessions keep running on the machine and show what you missed when you reconnect, with no tmux to set up on each host.",
    },
    {
      title: "Secrets delivered for you",
      body: "End-to-end encrypted variables reach terminals, pb exec, scripts, plain SSH and VS Code, so there is no decrypt step to script.",
    },
    {
      title: "Tunnels without a server to run",
      body: "Names that stay, on your own domain on every plan. You add the records Paperboat shows and certificates are issued for you.",
    },
    {
      title: "Team controls already built",
      body: "Team adds five roles, audit log export or sending to your own server or S3 bucket, and recordings archived to your own S3 bucket.",
    },
  ],
  theyWin: [
    {
      title: "Every part is open source",
      body: "OpenSSH is free software under a BSD-style license, and the tools around it, like frp and upterm, are open source too. Paperboat is public under AGPL-3.0, except its company sign-in and billing folder.",
      source: sources.openssh,
    },
    {
      title: "Works wherever ssh works",
      body: "Any host with sshd needs no extra software, and the same ssh runs on Linux, macOS and many other Unix systems.",
      source: sources.portable,
    },
    {
      title: "Mosh roams and echoes locally",
      body: "Mosh keeps a session across changing networks and echoes keystrokes locally on slow links. It is built for Wi-Fi, cellular and long-distance connections.",
      source: sources.mosh,
    },
    {
      title: "Open relays for terminal sharing",
      body: "Upterm shares a terminal over ssh, with a --read-only mode and a relay you can run yourself. Guests join with plain ssh.",
      source: sources.upterm,
    },
  ],
  together:
    "Many people keep plain ssh next to Paperboat. Paperboat gives each machine an ssh host name, so your existing tools and your jump host keep working while you move sessions, files, secrets and tunnels over one at a time.",
  cells: c,
  pricing: {
    lines: [
      "ssh, tmux, frp, sops and asciinema: free software",
      "Servers for the jump host and tunnel relay: you pay",
      "Patching, key rotation and fixes: your time",
    ],
    source: sources.openssh,
  },
  switching: [
    { text: "Install Paperboat on one machine and open a terminal on it. Windows uses a PowerShell installer." },
    {
      text: "Point your ssh tools at the generated host names. Keep your own ssh config for anything else.",
      code: "pb ssh devbox",
    },
    { text: "Move secrets into Paperboat variables, and point config sync at your dotfiles repository." },
    { text: "Replace tmux sessions, scp scripts and frp configs with terminals, send and tunnels as you go." },
  ],
  faq: [
    {
      q: "Does Paperboat replace OpenSSH?",
      a: "No. It works with plain ssh, scp, sftp and rsync through generated host names, with keys and host trust handled.",
    },
    {
      q: "Is a DIY stack cheaper?",
      a: "The software is free, and you pay for servers and for the time to patch and rotate keys. Paperboat Free is $0 for personal use, with 100 machines and 5 GB a month of hosted bandwidth.",
    },
    {
      q: "What about tmate for sharing?",
      a: "tmate's public servers shut down in July 2025, so a DIY stack now runs its own tmate-ssh-server or uses upterm. Paperboat shares a live session by invite, view-only or interactive.",
    },
    {
      q: "Can I still self-host?",
      a: "Yes. One tool, pbh, installs and updates all of Paperboat on your own server, free with no plan limits. Or run only a relay and edge beside our cloud.",
    },
    {
      q: "Can I keep using my dotfiles repository?",
      a: "Yes. Config sync takes settings from a Git repository you control, so you can point it at yours.",
    },
  ],
}
