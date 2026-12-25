# Paperboat CLI Threat Model

## Assets and trust boundaries

- Paperboat access and refresh credentials are high-value assets. On Linux and
  Windows they remain in the OS credential store, with owner-only `0600` files used
  automatically when the credential service is unavailable on a headless system. On
  macOS they are always owner-only `0600` files in a `0700` directory, never the
  Keychain: the service that shares the sign-in is a system LaunchDaemon, which has
  no login Keychain.
- Machine codes are short-lived approval handles, not credentials. They are shown
  only in the terminal and browser URL; tokens are never placed in URLs.
- The CLI treats environment descriptors, route URLs, machine paths, and server error
  messages as untrusted input. Descriptor validation and issuer binding happen
  before a terminal or file-transfer connection is opened.
- Private terminal, exec, temporary tunnel, SSH, and file content is end-to-end encrypted
  between the initiating CLI endpoint and the target machine endpoint. Direct QUIC, relay
  QUIC, WSS, relay HTTP/3, and relay HTTP/2 carry only authenticated ciphertext. WSS never
  carries file bytes. `paperboat-server` and `paperboat-edge` have no content-decryption
  key or support decryption path. Public-tunnel content is intentionally public and outside
  this claim, and so is an Inbox file downloaded in the web console, which both pass on in plaintext.
- Endpoint certificates bind account, endpoint ID, role, generation, and QUIC key,
  serial, and expiry under an authenticated registered signing key. CLI enrollment registers
  an independent machine signing identity under its account session; it does not require an
  older machine or download its private identity. Private signing and endpoint keys stay in
  their endpoint credential boundary and never enter a server/tunnel request, database, log,
  metric, diagnostic bundle, or audit record.

### Password-unlocked ENV vault

The master password and optional recovery code unlock the same encrypted personal/team
key inventory locally. Neither credential nor plaintext key inventory is sent to the
control plane. Each encrypted head authenticates its account, generations, credential
delegations and writer. Recovery requires normal account authentication and cannot grant
team membership or restore a revoked machine identity. Machine private identities are not
part of the vault. Password/recovery rotation cannot erase an already stolen historical
encrypted snapshot or previously disclosed keys and values.

Unlocked client custody uses the OS credential boundary. On macOS, Keychain holds a small
random wrapping key and an owner-only authenticated ciphertext file holds the bounded
record. Linux uses Secret Service; Windows uses the existing owner-protected DPAPI store.
Where no OS credential store is available (for example a headless Linux session), the unlocked
record is held only in the local daemon's memory for 15 minutes after `pb env unlock` (or `init` or `recover`) and is
never written to disk or a general file store.
Lock removes unlocked payloads while preserving encrypted recovery and pending publication.
Explicit removal is separate from logout and token cleanup. Hosts receive only selected
materialized values encrypted to their own recipient identity, never personal/team keys.

### ENV host-recipient custody

Native hosts retain the approved OS/systemd secure-store paths for the dedicated ENV
recipient key (HPKE with the post-quantum hybrid MLKEM768-X25519, `shared/hybridkem`). Portable OCI hosts (including Docker and Podman) and Firecracker guests use the
runtime's default writable state instead: a domain-separated key derived from the local machine
identity seals a separate recipient key in an authenticated AES-GCM envelope at
`environment/host-key.sealed`. The recipient private key is never accepted from an environment
variable, setup flag, mount, or server response, and it is never written as plaintext.

The writable state and machine identity must survive a restart for offline ENV recovery. If the
identity or state is recreated, the old envelope cannot be opened; the runtime creates a new
recipient only in new state and requires the normal server authorization for it. The server can
authorize and revoke the public recipient but cannot derive or decrypt the local wrapping key.

## Exposed operational metadata

The control plane and tunnel may process only the metadata needed for authorization, routing,
abuse control, and accounting: account/environment/endpoint opaque identifiers, operation and
intent identifiers, endpoint certificate public material and fingerprints, carrier and relay
region, attempt/network/route generations, candidate addressing during authenticated signaling,
timestamps and expiry, ciphertext lengths and counters, health states, and typed failure codes.
They also receive, in plaintext: a terminal's name and launch folder; its title, current folder, foreground
process and participants when a terminal list is read (live, not stored); the names, sizes and hashes of a live
send; an Inbox listing, and the bytes of an Inbox file the console downloads (streamed, not stored); published
ports, hosts, subnets and LAN scan results; and paths of skipped or conflicting config files.
They must not receive private keys, `pb exec` commands in plaintext, terminal output, SSH payloads, or the file
manifest and chunks of a stored send in plaintext.

## Threats and controls

| Threat | CLI control | Residual owner |
| --- | --- | --- |
| Machine-code phishing or brute force | Server-authoritative expiry/interval; user sees the complete URL and short code; no token in output | Server/dashboard rate limits and approval UX |
| Token theft or refresh replay | OS credential store (owner-only files on macOS), issuer-namespaced profiles, refresh rotation, durable revoke queue | Server session-family revocation |
| Malicious route or descriptor | Scheme, issuer, environment, endpoint, scope, generation, and expiry validation; no raw VM/public-TCP fallback | Server route authorization and `paperboat-edge` enforcement |
| Compromised relay or control plane | Authenticated registered signing keys and endpoint certificates, endpoint-authenticated QUIC handshakes, encrypted stream headers and records, replay/generation fencing | Traffic timing, endpoint addressing, ciphertext length, and authorized routing metadata remain observable. A host accepts terminal and Inbox credentials the control plane signs, so a compromised control plane can open a session as the owner. Peer keys come from the network configuration it signs, and ENV and recording keys are sealed to the public keys it returns, so it can also substitute a key for a new connection or the next share |
| Carrier downgrade | Authentication, authorization, certificate, protocol, revocation, and generation failures are terminal; only availability failures may select the next equally encrypted carrier | A network observer can block preferred carriers and force an allowed encrypted fallback |
| Terminal injection | Non-file bytes pass through unchanged; rewriting is limited to a bracketed paste frame | `pb` host-runtime terminal authorization |
| Compression side channel or decompression exhaustion | Each output event is an independent Zstandard frame with no dictionary or cross-session state; declared decoded size, frame content size, decoder memory, and concurrent codecs are bounded before delivery or ACK | A user controlling and observing the same authenticated terminal can still correlate its own input and output sizes |
| File traversal or substitution | Absolute regular files only; symlinks/traversal rejected; one descriptor is hashed and streamed; signed size policy | `pb` host-runtime transfer verification and cleanup |
| Static-serve traversal or source substitution | Loopback-only listener; pinned canonical source identity; root-scoped opens; dotfile, listing, traversal, and symlink-escape denial; identity revalidation before start and on every request | A user with local filesystem write access can make the source unavailable, but cannot silently replace the pinned source |
| Static-serve path disclosure | Source paths and browsing activity stay in owner-only local state and are omitted from control-plane, dashboard, telemetry, and diagnostics | An authorized local user can inspect their own descriptor and served path |
| Captured requests | Capture is off until the owner turns it on; captures stay in the machine's memory for at most 24 hours; inspecting and replaying are separate rights, checked again for every call | Captures are kept as sent: whoever may inspect and replay can act as the captured visitor on the service, cookies and tokens included |
| Compromised machine endpoint | CLI receives only short-lived, scoped operation credentials; endpoint revocation and generation fencing stop future authorization | Content already decrypted or keys already exposed on that endpoint cannot be recovered cryptographically |

## Incident actions

For a stolen machine, revoke its client session and endpoint certificate, then remove the
local profile with `pb logout`. For a suspected incompatible or tampered server, stop
retrying, capture only stable opaque IDs and fingerprints, and upgrade from a verified release.
Never bypass the common Paperboat transport. `pb ssh` and the managed OpenSSH ProxyCommand are
approved only because their SSH byte stream uses that transport and terminates at the machine's
existing system `sshd`.

Every CLI and machine signs its own endpoint certificate, and the server keeps the list of accepted keys;
no key above them is held by the owner. Loss or suspected compromise of one endpoint key revokes and
re-enrolls only that endpoint. Suspected compromise of the server's list requires revoking every endpoint
certificate, advancing the authorization generation, and re-pairing every CLI and machine endpoint.

The CLI intentionally cannot prove downstream revocation propagation;
`paperboat-server`, `paperboat-edge`, and `paperboat` must provide that evidence
in the release review.
