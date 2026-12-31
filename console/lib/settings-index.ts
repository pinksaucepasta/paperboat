/**
 * Every setting a person may look for by name, and the section it lives in: search (⌘K) finds these beside the pages
 * of `navigationGroups`. A section's anchor is its title in lower case with dashes (SectionHeading).
 */
export type SettingEntry = {
  title: string
  /** The page it is on, shown beside it. */
  page: string
  href: `/${string}`
  /** Other words people use for it. */
  words?: string
  /** Only in a team workspace. */
  team?: true
  /** Only where the server has it (lib/features.ts). */
  feature?: string
  /** Only where the server lacks it. */
  without?: string
}

export const settingsIndex: SettingEntry[] = [
  { title: "Profile", page: "Account", href: "/account#profile", words: "name email" },
  {
    title: "Privacy",
    page: "Account",
    href: "/account#privacy",
    words: "hide my email share usage statistics analytics",
  },
  { title: "Terminal", page: "Account", href: "/account#terminal", words: "theme colours colors dark light default" },
  {
    title: "File transfers",
    page: "Account",
    href: "/account#file-transfers",
    words: "direct relay transfer mode",
    without: "own_accounts",
  },
  {
    title: "Where you’re signed in",
    page: "Account",
    href: "/account#where-you-re-signed-in",
    words: "signed-in devices sessions app machines computers cli sign out",
  },
  { title: "Delete account", page: "Account", href: "/account/delete", words: "close remove" },

  { title: "Members", page: "Team", href: "/team", words: "people invite invitations roles seats", team: true },
  { title: "Delete or leave team", page: "Team", href: "/team#danger-zone", words: "remove danger zone", team: true },
  {
    title: "Security",
    page: "Team",
    href: "/team?tab=security",
    words: "company sign-in sso oidc saml single sign-on scim directory sync email domains",
    team: true,
  },
  { title: "Storage", page: "Team", href: "/team?tab=storage", words: "bucket s3", team: true },

  {
    title: "Policy file",
    page: "Access",
    href: "/access",
    words: "permissions rules acl grants ssh default access who can open new tunnel",
  },
  {
    title: "Approve new machines",
    page: "Access",
    href: "/access",
    words: "machine approval accept policy",
    team: true,
  },
  {
    title: "Private access",
    page: "Access",
    href: "/access",
    words: "private network allow_private_access policy",
    team: true,
  },
  {
    title: "Who can start recordings",
    page: "Access",
    href: "/access",
    words: "record recording replay session sharing policy",
    team: true,
  },
  { title: "Test access", page: "Access", href: "/access?tab=test", words: "policy try explain who can" },
  {
    title: "AI agents",
    page: "Access",
    href: "/access?tab=agents",
    words: "mcp claude codex cursor chatgpt connect agent",
  },
  { title: "Policy history", page: "Access", href: "/access?tab=history", words: "versions restore" },

  {
    title: "Services",
    page: "Machines",
    href: "/?tab=services",
    words: "port names publish subnet lan nas hosts local addresses 127.100 wake on lan wol",
  },
  {
    title: "Exit nodes",
    page: "Machines",
    href: "/?tab=services&type=exit",
    words: "browse through a machine internet proxy socks socks5 vpn",
  },
  { title: "Default domains", page: "Network", href: "/network/domains#default-domains", words: "addresses subdomain" },
  {
    title: "Your domains",
    page: "Network",
    href: "/network/domains#domains",
    words: "custom hostname dns certificate",
  },
  { title: "Regions", page: "Network", href: "/network/regions", words: "edges relays self-host" },
  { title: "Routing", page: "Network", href: "/network/regions#routing", words: "relay edge primary backup" },

  {
    title: "Sign-in",
    page: "Account",
    href: "/account#sign-in",
    words: "password second factor 2fa recovery codes provider",
    feature: "own_accounts",
  },
  {
    title: "Passkeys",
    page: "Account",
    href: "/account#passkeys",
    words: "sign in fingerprint face touch id security key webauthn",
    feature: "own_accounts",
  },
  {
    title: "Storage",
    page: "Account",
    href: "/account#storage",
    words: "bucket s3 recordings files",
    feature: "personal_bucket",
  },
  {
    title: "Plan",
    page: "Billing",
    href: "/billing#plan",
    words: "subscription upgrade invoice card payment",
    feature: "billing",
  },
  { title: "Seats", page: "Billing", href: "/billing#seats", words: "members", team: true, feature: "billing" },
  {
    title: "Add bandwidth",
    page: "Billing",
    href: "/billing#add-bandwidth",
    words: "top up traffic data",
    feature: "billing",
  },

  { title: "Activity", page: "Logs", href: "/logs", words: "audit events" },
  { title: "Network connections", page: "Logs", href: "/logs?view=network", words: "flow log traffic" },
  {
    title: "Vault",
    page: "Environment",
    href: "/environment#vault",
    words: "password passkey recovery code lock unlock",
  },
  { title: "Repositories", page: "Config sync", href: "/config#repositories", words: "github git dotfiles" },
  {
    title: "Team repositories",
    page: "Config sync",
    href: "/config#team-repositories",
    words: "github connect",
    team: true,
  },
]
