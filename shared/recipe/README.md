# Recipes: file, token and API (PLAN F26)

`shared/recipe` is the one owner of the recipe file (schema, validation, did-you-mean, canonical
JSON) and the token format, for the CLI, the server and, through the server's errors, the
console. The server parses the source it is sent with this same package.

## Schema

`schema.json` is the recipe file's JSON Schema, kept with the Go types in `recipe.go` (struct tags
hold each field's description, examples and limits). Print it
with `pb recipe schema` or read it at `GET /v1/schemas/recipe` (no sign-in; its `$id` names the release); every release publishes it as `recipe.schema.json`, and the
Latest release's copy is at `<repository>/releases/latest/download/recipe.schema.json`. Give it to an agent that
writes recipe files, or point a file at it with `"$schema"`. Change it with the types:
`TestSchemaAgreesWithParse` fails when they disagree.

## Token

`pbr_<id>_<secret>`: `id` 10 and `secret` 52 lowercase base32 characters (32 random bytes), 67
characters in all. The creator's computer makes it (`recipe.NewToken`); the server never sees the
secret. `Token.Auth()` (HKDF-SHA256 "paperboat recipe auth") is sent to the server, which stores
`sha256(auth)`; `Token.PrivateKey()` (HKDF "paperboat recipe key v2", a `shared/hybridkem` key) never leaves the
device, and vault keys are wrapped to `Token.PublicKey()`. Rotate keeps the `id` and changes the
secret.

## API

Byte fields (`auth`, `wrapped`, `sealed`, `envelope`) are standard base64. `{ws}` is `personal`
or the team id. Errors use the server envelope `{"error": {"code", "message", "details"}}`.

| Method and path | Who | Request | Response |
|---|---|---|---|
| `POST /v1/workspaces/{ws}/recipes` | personal: owner; team: owners, admins | `{name, source, token_id, auth, public_key, vault_wraps?: [{vault, wrapped}]}` | 201 `{recipe}`; same `token_id`+`auth` again returns the same recipe |
| `GET /v1/workspaces/{ws}/recipes` | members | `?limit=&offset=` | `{items: [Recipe], total, pagination}` |
| `GET /v1/workspaces/{ws}/recipes/{name}` | members | — | `{recipe, machines: [Machine]}` |
| `PUT /v1/workspaces/{ws}/recipes/{name}` | as create | `{source, vault_wraps?}` | `{recipe, previous, online_machines}` |
| `POST /v1/workspaces/{ws}/recipes/{name}/rotate` | as create | `{auth, public_key, confirm, vault_wraps (one per vault it reads, to the new key), machine_keys?: [{machine_id, sealed}]}` | `{recipe}`; no vault gets a new key |
| `POST /v1/workspaces/{ws}/recipes/{name}/revoke` | as create | `{confirm}` | `{recipe, impact}` |
| `GET /v1/workspaces/{ws}/env-vaults` | members | — | `{vaults: [Vault]}` (no envelope) |
| `POST /v1/workspaces/{ws}/env-vaults` | as create | `{name, wraps: [{recipient_kind: "account"\|"team", recipient_id, wrapped}]}` | 201 `{vault}` |
| `GET /v1/workspaces/{ws}/env-vaults/{name}` | members | — | `{vault}` with `envelope` and the caller's `wraps` |
| `PUT /v1/workspaces/{ws}/env-vaults/{name}/values` | as create | `{expected_revision, key_epoch, envelope}` | `{vault}` |
| `POST /v1/workspaces/{ws}/env-vaults/{name}/rekey` | as create | `{expected_key_epoch, envelope, wraps, recipe_wraps: [{recipe, wrapped}]}` | `{vault}`; recipes not listed lose access |
| `DELETE /v1/workspaces/{ws}/env-vaults/{name}` | as create | — | 204 |
| `POST /v1/auth/recipe-sessions` | anyone with the token | `{token_id, auth, client_label, device_type: "desktop"\|"server"\|"container", os}` | CLI token set + `account_id` (the recipe's account, owner of its machines) + `recipe: {id, name, revision, workspace, recipe}` |
| `GET /v1/recipe-machine` | a recipe session (bearer) | — | `{id, name, revision, recipe, vaults: [{name, key_epoch, revision, envelope, wrapped}], machine_key?}` |
| `PUT /v1/recipe-machine/tunnels/{tunnel_id}` | a paired recipe session | `{entry}`: the key of the `tunnels` entry it made this tunnel from | 204; the server lets the people in whom the stored recipe names there. 404 for a tunnel of another machine or an entry the recipe no longer has |
| `PUT /v1/recipe-machine/apply` | a paired recipe session | `{revision, sections: {env\|config\|tunnel: any}, public_key?}` (the machine's own `shared/hybridkem` key; rotate seals the new recipe key to it) | 204 |

```text
Recipe  {id, name, workspace, revision, token ("pbr_<id>_…"), source, recipe (canonical),
         created_by ("user:<email>"), created_at, updated_at, expires_at, last_used_at, rotated_at,
         machines, max_machines?, public_key (Token.PublicKey: pb recipe update and the console wrap
         a newly read vault's key to it without the token)}
Machine {id, name, online, last_seen_at, applied_revision, apply_state, remove_at, public_key?}
Vault   {name, key_epoch, revision, envelope?, wraps, recipes}
impact  {machines: [{id, name, online}], vaults: [name]}
```

A recipe machine waits on the machine-event topic `recipe` (POST /v1/machines/{id}/events/wait) and
refetches `GET /v1/recipe-machine` when it moves: on update, rotate, and a value change or new key
of a vault the recipe reads. A `reach` tag no machine carries yet is accepted and matches once
a machine has it.

An edited recipe reaches the machines made from it. On the server, with the save: `tags` (one logged version of the access
policy; a tag the edit drops is taken from them also when somebody gave them the same tag by hand, every other tag stays),
`reach` and the people in a tunnel's `allow` (whoever is taken off is out at once). On each machine, when it hears of it:
tunnels, services, `exit_node`, `env` and `config`; without `config` the sync the recipe started ends and the files stay (a sync by the
machine's own config sync file goes on). `config` is the machine's own choice: it wins over a policy's `config_sync` rule,
unless the team's rule says `"allow_other_repository": false`.
`machine_lifetime` is for machines that pair later.

The people in `allow` are let in on the right of whoever last changed them in the recipe: without the right to share a
tunnel on that machine, the save is refused, or, for a tunnel made later, that tunnel stays with its owner and the machine's
row on the recipe's page says so.

A tunnel's `subdomain` belongs to one tunnel at a time. Of several machines from one recipe the first gets it; the others
are refused with "already taken", which their row on the recipe's page shows, and try again until it is free.

Pairing from a recipe: `POST /v1/auth/recipe-sessions`, then `POST /v1/machines/setup` with that
session's bearer (as `pb setup` today). Setup makes the machine the recipe's in one transaction:
counted against `max_machines`, shared into a team recipe's team, tagged with the recipe's tags
(one policy version authored by the recipe), given its `machine_lifetime` deadline, and bound to
the session (the reach never limits the machine's own pb).

A recipe session acts as the creator in the recipe's workspace only (another `workspace` is 403).
Its writes are limited to its own machine (`/v1/machines/<own>/…`, `/v1/environment/hosts/<own>/…`),
setup, `/v1/recipe-machine…`, and machine actions whose authorization checks the reach (exec,
terminal, files, private access descriptors); anything else is 403 `outside_recipe_reach`. A
machine action outside `reach` is 403 `outside_recipe_reach`.

Errors:

| Code | Status | When; details |
|---|---|---|
| `invalid_recipe` | 422 | the file; `errors: [{line, column, path, message, text}]` (`text` is `file:line:col: message`) |
| `invalid_recipe_reach` | 422 | a `reach` name the workspace policy does not have; `errors` (policy errors) |
| `unknown_vault`, `unknown_repository` | 422 | `{kind, name, known, suggestion}` |
| `vault_key_missing` | 422 | the recipe newly reads a vault and no `vault_wraps` entry carries its key; `{vault}` |
| `recipe_name_taken` | 409 | another live recipe has the name |
| `confirmation_required` | 409 | rotate/revoke without the current code; `{confirm, impact}` |
| `forbidden` | 403 | a team member who is not an owner or admin |
| `recipe_invalid` | 401 | unknown token, wrong auth, or revoked |
| `recipe_expired` | 401 | `{recipe, at}` |
| `recipe_replaced` | 401 | an older token after rotate; `{recipe, at}` |
| `recipe_full` | 409 | `{recipe, max_machines}` (session start and setup) |
| `recipe_machine_exists` | 409 | setup of an existing machine by a recipe session not bound to it: a recipe install only adds new machines (the server only limits recipe sessions to new machines; it is not machine consent) |
| `recipe_session_used` | 409 | a recipe session that already set up a machine sets up another one; run the recipe install again for a new session |
| `vault_in_use` | 409 | deleting a vault a recipe reads |

Machines leave a recipe through the `pb machine revoke` path: revoke removes all of them;
`machine_lifetime` removes each when it ends; `remove_after_offline` removes a machine that has
been offline that long (cancelled while it is online; the server checks every minute).

## Vault crypto

`wrapped`, `sealed` and `envelope` bytes have one format, implemented once in `vault.go` (CLI,
daemon and the browser's `cli/cmd/environmentvault-wasm`): a vault key is wrapped to a public key
(recipe `public_key`, account ENV sharing key) with `shared/hybridkem`: HPKE with the post-quantum hybrid
MLKEM768-X25519 (`enc || ciphertext`, info `RecipientInfo(vault, "recipe:<token_id>" | "account:<id>")`), or to a
team's ENV key with AES-256-GCM; values are one JSON object sealed with AES-256-GCM under the vault key.

Removing access never re-keys (user rule 2026-11-16): revoking a recipe stops its token, revokes its
machines and drops its wraps; rotating moves only the recipe's own wraps to the new key. A vault gets
a new key only when someone asks for it (`rekey`).
