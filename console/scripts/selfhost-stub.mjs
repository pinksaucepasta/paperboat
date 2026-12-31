// What a server with its own accounts answers on top of pages-stub.mjs, for the pictures of its pages: the cookie
// pb-stub=selfhost picks it. Nothing real is read or sent.
const now = Date.now()
const hour = 3_600_000
const day = 24 * hour
const ago = (ms) => new Date(now - ms).toISOString()
const ahead = (ms) => new Date(now + ms).toISOString()

export const selfhostFeatures = ["own_accounts", "mail", "server_storage", "personal_bucket", "github_token"]

const recovery_codes = Array.from({ length: 10 }, (_, i) => `k4${i}d-92mf-xq7p-h3ta`)
const port = (protocol, ports, use) => ({ protocol, ports, use, state: "open" })
const server = {
  server_id: "srv_mine",
  id: "eu-1",
  name: "Frankfurt 1",
  region: "eu",
  address: "203.0.113.20",
  version: "2026.12.30",
  created_at: ago(40 * day),
  paired: true,
  last_seen_at: ago(20_000),
  tunnels: { on: true, ready: true },
  relay: { on: true, ready: true },
  ports: {
    rules: [
      port("tcp", "7277", "pairing"),
      port("tcp", "443", "https"),
      port("tcp", "7272", "carrier"),
      port("udp", "7273", "carrier"),
      port("tcp", "7274", "relay"),
      port("udp", "7275", "relay"),
    ],
    checked_at: ago(10 * 60_000),
    checking: false,
  },
}
// A node added by its code is listed like any other.
const added = { ...server, server_id: "srv_added", id: "hetzner-1", name: "hetzner-1", address: "203.0.113.40" }
const signedIn = { state: "signed_in" }

/** The accounts connected with an access token; kern-studio's has expired. */
export const github = (...logins) => ({
  accounts: logins.map((login, i) => ({
    id: String(i + 1),
    login,
    scopes: [],
    missing_scopes: [],
    last_validated_at: ago(day),
    install_required: false,
    reconnect_required: login === "kern-studio",
  })),
  config_repo_provisioned: false,
  token_url:
    "https://github.example.test/settings/personal-access-tokens/new?name=Paperboat+config+sync&contents=write",
  team_token_url:
    "https://github.example.test/settings/personal-access-tokens/new?name=Paperboat+team+config&contents=read",
})

/** The same accounts and team repositories after an admin made the server's GitHub App. */
export const signInChanged = {
  "github/status": {
    config_repo_provisioned: false,
    accounts: github("lisa-kern").accounts.map((each) => ({
      ...each,
      reconnect_required: true,
      sign_in_changed: true,
    })),
  },
}

const invited = (email) => ({
  invitation_id: "inv_new",
  team_id: "acme",
  account_id: "",
  role: "member",
  generation: 8,
  email,
  expires_at: ahead(30 * day),
  url: `https://app.boat.example.test/link#token=${"k4Qd92mfXq7ph3ta".repeat(2)}`,
})

/** By method and path (after /v1/). Without mail (cookie pb-stub=selfhost-nomail) an invitation comes with its link. A password sign-in's answer follows its email, to reach every step. */
export function selfhost(method, path, body, mail = true, me = "") {
  const gets = {
    "auth/options": {
      password: true,
      registrations: "everyone",
      providers: [{ provider_id: "company", name: "Pocket ID" }],
      mail: true,
      passkeys: true,
    },
    "auth/passkeys": {
      user_handle: "bGlzYQ",
      passkeys: [
        { id: "cGhvbmU", name: "iCloud Keychain", created_at: ago(40 * day), last_used_at: ago(3 * hour) },
        { id: "a2V5", name: "Security key", created_at: ago(90 * day), last_used_at: null },
      ],
      maximum: 10,
    },
    "auth/methods": {
      password: true,
      second_factor: { on: true, required: false, recovery_codes_left: 7 },
      providers: [
        { provider_id: "company", name: "Pocket ID", email: "lisa@example.test", connected_at: ago(20 * day) },
      ],
    },
    "auth/sessions": [
      {
        session_id: "s1",
        current: true,
        client: "Web console",
        address: "203.0.113.24",
        created_at: ago(2 * day),
        last_seen_at: ago(0),
        expires_at: ahead(28 * day),
        count: 1,
      },
      {
        session_id: "s2",
        current: false,
        client: "Chrome on Linux",
        address: "198.51.100.7",
        created_at: ago(9 * day),
        last_seen_at: ago(3 * hour),
        expires_at: ahead(21 * day),
        count: 9,
      },
      {
        session_id: "s3",
        current: false,
        client: "Pixel 9",
        created_at: ago(12 * day),
        last_seen_at: ago(2 * day),
        expires_at: ahead(18 * day),
        count: 1,
      },
    ],
    "me/bucket": {
      endpoint: "https://s3.example.test",
      region: "eu-central-1",
      bucket: "lisa-files",
      prefix: "paperboat",
      path_style: false,
      access_key_id: "AKIDEXAMPLE",
      checked_at: ago(hour),
    },
    "auth/agent-requests/req_1": {
      client_name: "Claude Code (paperboat)",
      redirect_address: "http://127.0.0.1:52817",
      expires_at: ahead(10 * 60_000),
    },
    "auth/agent-requests/req_2": {
      client_name: "Claude",
      redirect_address: "https://claude.example.test",
      expires_at: ahead(10 * 60_000),
    },
    // No GitHub app: accounts connected with an access token, one of them ended.
    "github/status": github("lisa-kern", "kern-studio"),
    "config-repositories/candidates": {
      items: ["dotfiles", "machine-config"].map((name) => ({
        provider: "github",
        external_id: `gh_${name}`,
        display_name: `lisa-kern/${name}`,
        default_branch: "main",
      })),
      failed_accounts: [
        {
          account_id: "2",
          login: "kern-studio",
          code: "github_reconnect_required",
          message: "GitHub no longer accepts this connection. Connect the account again.",
        },
      ],
      next_cursor: "",
    },
    "config-repositories": {
      items: [
        {
          id: "cfg_dot",
          provider: "git",
          external_ref: "git@git.example.test:lisa/dotfiles.git",
          display_name: "dotfiles",
          machine_count: 2,
        },
      ],
      pagination: { total: 1, limit: 20, offset: 0 },
    },
    "server-version": { version: "26.12.4", commit: "a".repeat(40) },
    "selfhost/regions": [{ id: "eu", name: "Europe", node_prefix: "eu", machines: 1 }],
    "selfhost/ports": [
      ["tcp", "7277", "pairing"],
      ["tcp", "443", "https"],
      ["udp", "443", "http3"],
      ["tcp", "80", "http"],
      ["tcp", "7272", "carrier"],
      ["udp", "7273", "carrier"],
      ["tcp", "7274", "relay"],
      ["udp", "7274", "relay_address"],
    ].map(([protocol, ports, use]) => ({ protocol, ports, use })),
    "selfhost/servers": { items: [server, added], total: 2, pagination: { total: 2, next_offset: null } },
  }
  if (method === "GET") return gets[path]
  if (!mail && path === "teams/acme/invitations") return invited(body.email)
  if (!mail && path === "teams/acme/invitations/inv_1/resend")
    return {
      ...invited("farah@example.test"),
      state: "pending",
      created_by: "acc_1",
      display_name: "Acme",
      created_by_email: "ben@example.test",
      created_by_name: "Ben Osei",
      created_at: ago(2 * day),
      last_sent_at: null,
      from_directory: false,
      delivery_state: "unconfigured",
    }
  if (path === "github/native-links/link_1/review")
    return {
      account_email: "lisa@example.test",
      machine_name: "box-1",
      requested_at: ago(60_000),
      expires_at: ahead(9 * 60_000),
      token_url: github().token_url,
    }
  // GitHub's answer to a connect that was for a team's repository; the code picks which.
  if (path === "github/oauth/callback")
    return {
      ...signInChanged["github/status"],
      accounts: github("lisa-kern").accounts,
      connected_account_id: "1",
      return_to: `/config?workspace=acme&repository=${body.code === "invisible" ? 102 : 101}&person=${me}`,
    }
  if (path === "teams/acme/config-repositories/101" && method === "PUT") return {}
  if (path === "teams/acme/config-repositories/102" && method === "PUT")
    return {
      refused: 409,
      code: "repository_unavailable",
      message:
        "GitHub does not give the Paperboat app access to this repository. Add it to the app on GitHub, then try again.",
    }
  if (path === "github/oauth/start") return { authorization_url: "https://github.example.test/login/oauth/authorize" }
  if (path === "teams/acme/config-repositories" && body.token === "github_pat_writes")
    return {
      refused: 400,
      code: "github_token_writes",
      message:
        "This token can change the repository. On GitHub, set the Contents permission to Read-only, and Administration to No access.",
    }
  if (path === "github/accounts")
    return body.token.startsWith("ghp_")
      ? {
          refused: 400,
          code: "github_token_classic",
          message:
            "This is a classic token, which reaches everything in your GitHub account. Make a fine-grained token on GitHub: set Repository access to Only select repositories with your private config repository, and the Contents permission to Read and write.",
        }
      : { ...github("lisa-kern"), connected_account_id: "1" }
  if (path === "auth/password/sign-in")
    return {
      state: body.email?.startsWith("factor")
        ? "second_factor"
        : body.email?.startsWith("setup")
          ? "second_factor_setup"
          : body.email?.startsWith("confirm")
            ? "confirm_email"
            : body.email?.startsWith("waiting")
              ? "waiting"
              : "signed_in",
    }
  if (path === "auth/second-factor/verify" && body.code === "000000")
    return { refused: 401, code: "wrong_code", message: "That code was not accepted." }
  if (path === "auth/links/inspect" && ["reset", "confirm"].includes(body.token))
    return {
      kind: body.token === "reset" ? "reset" : "confirm_email",
      expires_at: ahead(day),
      email: "lisa@example.test",
      needs_name: false,
      needs_password: body.token === "reset",
    }
  if (path === "auth/links/inspect")
    return {
      kind: "invitation",
      expires_at: ahead(day),
      email: "lisa@example.test",
      team_name: "Acme",
      needs_name: true,
      needs_password: true,
    }
  if (path === "auth/second-factor/setup")
    return {
      secret: "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP",
      otpauth_url: "otpauth://totp/Paperboat:lisa?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=Paperboat",
    }
  if (path === "auth/second-factor/setup/confirm") return { recovery_codes }
  if (path === "selfhost/share-codes/inspect") return {}
  if (path === `selfhost/servers/${server.server_id}/share-code`)
    return { code: "Q4M2-7KXA", expires_at: ahead(15 * 60_000) }
  if (path.startsWith("auth/")) return signedIn
}
