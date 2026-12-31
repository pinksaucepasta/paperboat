# Threat model

For people who review Paperboat's design. The security page of the website is the short version for users, and
[SECURITY.md](../../SECURITY.md) says how to report a vulnerability.

## Trust boundaries

- **Between machines, and between a browser and a machine**, content is end-to-end encrypted: terminals, `pb exec`,
  SSH, file transfers, the Inbox, private access to ports, terminal details and request inspector captures. The server
  and the edge hold no key that opens it. Machines reach each other directly over QUIC, or through a relay over QUIC
  or WSS, which sees only ciphertext.
- **Tunnels are not end-to-end.** The edge ends the visitor's TLS and reads HTTP requests, also of `--private` and
  `--team` tunnels, and passes TCP and UDP on as they are. A `tls` route is forwarded without being decrypted.
- **The control plane is trusted to say who is who.** It signs the network configuration, which names each machine's
  public keys, and the short-lived credentials a machine accepts. What follows from that is in the table below.
- Descriptors, URLs, paths and error messages from a server are untrusted input. Issuer, target, scope and expiry are
  checked before a connection is opened.

## Keys and credentials

- Each machine makes its own WireGuard, signing and QUIC keys. They stay in owner-only files in its state directory,
  on every system. A computer that is only signed in keeps them where its sign-in is. Each endpoint signs its own
  certificate, which binds account, endpoint, role, generation, QUIC key and expiry. The server keeps the list of
  accepted signing keys.
- The sign-in of `pb` is kept in Secret Service on Linux and with DPAPI on Windows. On macOS, and on a Linux system
  without a credential store, it is an owner-only `0600` file in a `0700` directory. The service that shares the
  sign-in on macOS is a system LaunchDaemon, which has no login Keychain.
- The code `pb login` shows is a short-lived approval handle, not a credential. Sign-in tokens are never put in a URL.
  The key of a single tunnel can be, for a sender that cannot set a header.
- The server stores tokens and codes as hashes. What it has to open again is stored encrypted, with a key that is not
  in the database: recipes, tunnel rules, the access to GitHub and to a team's bucket, the sign-in provider's tokens,
  the keys that sign SSH certificates, and for a few minutes a new token whose answer may have been lost.

### ENV vault

The password and the optional recovery code unlock the vault's keys locally. Neither is sent to the control plane, nor
are the keys in readable form. Each encrypted head authenticates its account, generations, delegations and writer.
Recovery needs a normal sign-in and cannot grant team membership or restore a revoked machine.

Unlocked keys are kept in Secret Service on Linux and with DPAPI on Windows. On macOS the Keychain holds a small
wrapping key, and an owner-only file holds the encrypted record. Where no credential store is available, the daemon
holds the keys in memory until `pb env lock`, a sign-out or a restart, and never writes them to disk.

In a browser the opened keys are held by a worker, and sealed with a non-extractable key of that browser so that a page
load does not ask for the password again. Locking, signing out or an ended session removes them. Someone who controls
the browser profile of a signed-in person can use an unlocked vault; "Lock automatically" on the Account page limits how
long.

A machine receives a key for each scope it is authorized for (the person's values, its own, a team's), sealed to its
own key with the hybrid of ML-KEM-768 and X25519 (`shared/hybridkem`). That key opens the whole scope and nothing
else: it is derived from the vault's root key, which a machine never receives. On Windows that key is in the DPAPI
store. On Linux and macOS it is in `environment/host-key.sealed`, encrypted with a key derived from the machine's
identity, an owner-only file in the same state directory. It is never accepted from an environment variable, a flag, a
mount or a server response. When the machine's state is created anew, the machine needs a new authorization.

Rotating a password or key cannot undo what was already copied. A member who leaves loses access and the server's copy
of their team key at once; the team key itself is replaced with `pb env team rotate`.

## What the servers can read

- The account's email and name. Machines: name, system, version, workspace folder, addresses, public keys, online
  state.
- Connections: from, to, when, path, bytes and purpose, with the login name for SSH and the port for private access.
- Names: terminals, tunnels, domains, access keys, ENV variables and who may receive them. Published ports, hosts and
  subnets.
- Sends: number of files, total size and delivery state. For a send that waits in a bucket also the exact size of each
  file and the SHA-256 of each encrypted part.
- Recordings: machine, people, system user, times, size, exit code, and who a shared one is for.
- Config sync: the repository, revisions, and the paths and sizes of files that were skipped, conflict or need review.
- The audit log, with IP address and program.
- For up to 24 hours: the result of a LAN scan.

They never receive private keys, environment passwords, ENV values, terminal content, a terminal's title, folder or program,
`pb exec` commands in readable form, SSH traffic, file names or contents, Inbox listings, or recordings.

## Threats and controls

| Threat | Control | What remains |
| --- | --- | --- |
| Phishing or guessing a login code | The server sets expiry and rate limits. The user sees the full link and the code. | Someone who approves a stranger's code lets them in. |
| Stolen or replayed token | Credential store or owner-only file. Refresh tokens rotate, and reusing an old one ends the session after a 30-second grace for a lost answer. | Whoever runs code as the user can act as the user. |
| Malicious descriptor or route | Issuer, target, scope and expiry are checked. There is no fallback to an unencrypted path. | None known. |
| Compromised relay | It carries WireGuard ciphertext, and both ends verify each other's certificates. | It sees addresses, times and sizes. |
| Compromised control plane | Updates need a release key it does not have. Stored ENV values and recordings are encrypted with keys it does not have. | It can sign access, SSH certificates included, and open a session as the owner. It can name a false key for a new connection or the next share. |
| Forced downgrade | A refused authorization ends the connection. Any other failure may lead to another path, which has the same encryption and checks the same pinned certificates. | An observer can block a path and force a slower one. |
| Terminal injection | Output passes unchanged. Input is rewritten only inside a bracketed paste, where a local file path becomes the path of the uploaded file. | A program the user runs can print anything. |
| Decompression bombs and compression side channels | Every compressed output event is its own Zstandard frame with declared, bounded sizes. | Someone who controls and observes the same terminal can compare sizes. |
| File traversal or substitution | Regular files only. Symlinks inside a sent folder are left out; one the user names is resolved first. Contents are hashed while they are sent. | None known. |
| Captured requests | Capture is off until the owner turns it on. Captures stay in the machine's memory for up to 24 hours. Viewing and replaying are separate rights, checked on every call. | Headers and bodies are kept as sent, so a viewer sees the visitor's cookies and tokens. |
| Compromised machine | Credentials are short-lived and scoped. Revoking the machine stops further access. | What it already had cannot be taken back. |

## After an incident

- **A lost or stolen machine:** `pb machine revoke <machine>`, then `pb env team rotate` for the teams it had keys of,
  and change the secrets it held. Other machines are not affected.
- **A compromised control plane:** the operator revokes every endpoint certificate in the database, and every machine
  is paired again.
