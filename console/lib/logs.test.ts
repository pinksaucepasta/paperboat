import { expect, test } from "bun:test"
import {
  actorName,
  changeLines,
  detailLines,
  eventSentence,
  exportHref,
  flowParams,
  flowTitle,
  logPoll,
  pathText,
  rangeWindow,
  readLogFilters,
  reasonText,
  switchView,
  targetHref,
  targetLabel,
  writeLogFilters,
  type ActivityEvent,
  type Flow,
} from "@/lib/logs"
import { activityParams, defaultLogFilters, protocols } from "@/lib/logs-params"
import openapi from "../../server/docs/openapi.json"

const read = (query: string) => readLogFilters(new URLSearchParams(query))

test("filters round-trip through the URL, writing only what differs from the defaults and keeping other keys", () => {
  const filters = read(
    "view=network&member=acct_1&range=custom&since=2026-12-01T00:00:00.000Z&until=2026-12-02T00:00:00.000Z&result=denied&protocol=ssh",
  )
  expect(filters).toMatchObject({ view: "network", member: "acct_1", range: "custom", denied: true, protocol: "ssh" })
  const params = new URLSearchParams("machine=m1&q=stale&area=team")
  writeLogFilters(filters, params)
  expect(params.get("machine")).toBe("m1")
  expect(params.has("q")).toBe(false)
  expect(params.has("area")).toBe(false)
  expect(readLogFilters(params)).toEqual(filters)
  writeLogFilters(defaultLogFilters, params)
  expect(params.toString()).toBe("machine=m1")
})

test("one connection's activity is asked for by its id", () => {
  const filters = read("connection=access_1")
  const params = activityParams({ workspace: "personal", machineId: "m1", filters })
  expect(params.get("access_session_id")).toBe("access_1")
  expect(switchView(filters, "network").connection).toBe("")
})

test("unknown URL values read as the defaults", () => {
  const filters = read("view=nope&range=year&area=share&protocol=ftp&since=2026-12-01T00:00:00Z")
  expect(filters).toEqual(defaultLogFilters)
  // since/until only mean something with a custom range, and must be times.
  expect(read("range=custom&since=garbage").since).toBe("")
})

test("switching views keeps member, range and result and resets the view's own filters", () => {
  const activity = {
    ...read("member=a&range=week&result=denied"),
    area: "team" as const,
    action: "invitation.sent",
    q: "bob",
  }
  const network = switchView(activity, "network")
  expect(network).toMatchObject({
    view: "network",
    member: "a",
    range: "week",
    denied: true,
    area: "all",
    action: "",
    q: "",
  })
  expect(switchView({ ...network, protocol: "ssh" }, "activity").protocol).toBe("all")
})

test("each view sends its own parameter names", () => {
  const filters = { ...read("member=a&result=denied&area=machines&action=x.y&q=z"), protocol: "ssh" as const }
  const scope = { workspace: "team-a", machineId: "m1", filters, since: "2026-12-01T00:00:00.000Z" }
  expect(activityParams(scope).toString()).toBe(
    "workspace=team-a&machine_id=m1&actor=a&area=machines&action=x.y&q=z&result=denied&since=2026-12-01T00%3A00%3A00.000Z",
  )
  expect(flowParams(scope).toString()).toBe(
    "workspace=team-a&machine_id=m1&src_account_id=a&consumer=ssh&outcome=denied&since=2026-12-01T00%3A00%3A00.000Z",
  )
  expect(exportHref({ ...scope, filters: { ...filters, view: "network" } }, "csv")).toStartWith("/api/v1/flows/export?")
  expect(exportHref(scope, "jsonl")).toStartWith("/api/v1/activity/export?")
})

test("a range resolves to a window at a moment; custom keeps its own ends", () => {
  const now = Date.parse("2026-12-09T12:00:00Z")
  expect(rangeWindow(read("range=day"), now)).toEqual({ since: "2026-12-08T12:00:00.000Z" })
  expect(rangeWindow(read("range=day"), 0)).toEqual({})
  expect(rangeWindow(read(""), now)).toEqual({})
  expect(rangeWindow(read("range=custom&since=2026-12-01T00:00:00.000Z"), now)).toEqual({
    since: "2026-12-01T00:00:00.000Z",
    until: undefined,
  })
})

const event = (actor: ActivityEvent["actor"], target?: ActivityEvent["target"]) => ({ actor, target }) as ActivityEvent

test("actors read as people or named systems, never as blank", () => {
  expect(actorName(event({ kind: "user", id: "me" }), "me")).toBe("You")
  expect(actorName(event({ kind: "user", id: "x" }))).toBe("Unknown user")
  expect(actorName(event({ kind: "user", id: "x" }), "me", new Map([["x", "Ann"]]))).toBe("Ann")
  expect(actorName(event({ kind: "api_token", id: "x", email: "a@example.test" }))).toBe("a@example.test (API token)")
  expect(actorName(event({ kind: "user", id: "x", email: "a@example.test" }), "me", new Map([["x", "Ann"]]))).toBe(
    "Ann",
  )
  expect(actorName(event({ kind: "recipe", id: "x" }))).toBe("Recipe")
  expect(actorName(event({ kind: "operator", id: "x" }))).toBe("Paperboat")
  expect(actorName(event({ kind: "agent", id: "x", email: "a@example.test", token_id: "c1" }))).toBe(
    "a@example.test (AI agent)",
  )
})

test("a change reads as before and after", () => {
  const changes = [
    { field: "role", before: "member", after: "admin" },
    { field: "required", before: false, after: true },
    { field: "owner", before: "", after: "ann" },
  ]
  expect(changeLines({ changes } as ActivityEvent)).toEqual([
    ["Role", "member to admin"],
    ["Required", "off to on"],
    ["Owner", "none to ann"],
  ])
})

test("repeated change fields are numbered while single fields keep their name", () => {
  const changes = [
    {
      field: "rule",
      before: "allow role:admin on env:team: env_read",
      after: "allow role:admin on env:team: env_read, env_write",
    },
    { field: "role", before: "member", after: "admin" },
    { field: "rule", before: "", after: "allow role:member on machine:db1: exec" },
  ]
  expect(changeLines({ changes } as ActivityEvent)).toEqual([
    ["Rule 1", "allow role:admin on env:team: env_read to allow role:admin on env:team: env_read, env_write"],
    ["Role", "member to admin"],
    ["Rule 2", "none to allow role:member on machine:db1: exec"],
  ])
})

test("targets with a page link to it; others stay text", () => {
  expect(targetHref({ kind: "machine", id: "m/1" })).toBe("/machines/m%2F1")
  expect(targetHref({ kind: "machine_ssh_target", id: "m/1" })).toBe("/machines/m%2F1")
  expect(targetHref({ kind: "recording", id: "r1" })).toBe("/recordings/r1")
  expect(targetHref({ kind: "policy", id: "p" })).toBe("/access")
  expect(targetHref({ kind: "account", id: "u1" })).toBe("/team")
  expect(targetHref({ kind: "billing_workspace", id: "personal:u1" })).toBe("/billing")
  expect(targetHref({ kind: "team", id: "t" })).toBeUndefined()
  expect(targetLabel({ kind: "user", id: "u1", name: "a@example.test", display_name: "Ana" })).toBe("Ana")
  expect(targetLabel({ kind: "user", id: "u1", name: "a@example.test", display_name: "Ana" }, true)).toBe(
    "Ana (a@example.test)",
  )
  expect(targetLabel({ kind: "tunnel", id: "t1", name: "web" }, true)).toBe("web")
})

test("refusal codes read as words", () => {
  expect(reasonText("team_sso_required")).toBe("Needs company sign-in")
  expect(reasonText("some_new_code")).toBe("Some new code")
  expect(reasonText(undefined)).toBe("")
})

test("a relayed or edge path names its node; a direct one does not", () => {
  expect(pathText({ mode: "relay", node_id: "node_1", node_name: "Mumbai 1" })).toBe("Relay via Mumbai 1")
  // Never the ID.
  expect(pathText({ mode: "relay", node_id: "node_1", node_name: "" })).toBe("Relay")
  expect(pathText({ mode: "direct", node_id: "", node_name: "" })).toBe("Direct")
})

test("the protocol list is the server's flow consumer set", () => {
  const consumers = openapi.components.schemas.Flow.properties.protocol.enum
  expect(
    Object.keys(protocols)
      .filter((p) => p !== "all")
      .sort(),
  ).toEqual([...consumers].sort())
})

test("an agent's details leave out its ids and what the event already says", () => {
  const details = { client_id: "client_1", client_name: "Codex", tool: "tunnel_list", source: "hosted" }
  expect(detailLines({ action: "agent.tool_called", details })).toEqual([["Source", "hosted"]])
  expect(detailLines({ action: "tunnel.created", details: { client_id: "x" } })).toEqual([["Client id", "x"]])
})

test("a tunnel event shows its address in details and not in its sentence", () => {
  const event = {
    action: "tunnel.deleted",
    phrase: "deleted the tunnel",
    actor: { kind: "user", id: "me" },
    target: { kind: "tunnel", id: "tun_1", name: "game" },
    details: { hostname: "game.tunnels.example.test:24567" },
  } as unknown as ActivityEvent
  expect(eventSentence(event)).toBe("Deleted the tunnel game")
  expect(detailLines(event)).toEqual([["Hostname", "game.tunnels.example.test:24567"]])
})

test("logs refresh only on the first page and pause while paging or reading a row", () => {
  expect(logPoll(undefined)).toBe(15_000)
  expect(logPoll(1)).toBe(15_000)
  expect(logPoll(2)).toBe(false)
  expect(logPoll(1, true)).toBe(false)
})

test("an event is one whole sentence, with what it happened to", () => {
  const said = (
    phrase: string,
    target: Partial<ActivityEvent["target"]> & { kind: string },
    more: Partial<ActivityEvent> = {},
  ) =>
    eventSentence({
      action: "x.y",
      phrase,
      actor: { kind: "user", id: "me" },
      target: { id: "t1", ...target },
      ...more,
    } as ActivityEvent)
  const homelab = { machine: { id: "m1", name: "homelab" } }

  expect(said("added the domain", { kind: "workspace_domain", name: "example.test" })).toBe(
    "Added the domain example.test",
  )
  expect(said("changed join-code access to", { kind: "terminal_session", name: "build" }, homelab)).toBe(
    "Changed join-code access to build on homelab",
  )
  expect(said("removed the machine", { kind: "user_machine", name: "homelab" }, homelab)).toBe(
    "Removed the machine homelab",
  )
  expect(said("renewed the network certificate", { kind: "user_machine", name: "homelab" }, homelab)).toBe(
    "Renewed the network certificate on homelab",
  )
  expect(said("changed a member's role", { kind: "team", name: "Acme" })).toBe("Changed a member's role in Acme")
  expect(said("renamed the team", { kind: "team", name: "Acme" })).toBe("Renamed the team Acme")

  // Nothing has a name left.
  expect(said("changed join-code access to", { kind: "terminal_session" })).toBe(
    "Changed join-code access to a terminal",
  )
  expect(said("added the domain", { kind: "workspace_domain" })).toBe("Added a domain")
  expect(said("let the tunnel expire:", { kind: "tunnel" })).toBe("Let the tunnel expire")
  expect(said("let the tunnel expire:", { kind: "tunnel", name: "web" })).toBe("Let the tunnel expire: web")
  expect(
    said("replayed a recording from", { kind: "personal_recording", id: "me" }, { action: "recording.replayed" }),
  ).toBe("Replayed a recording from a machine")
  expect(said("disconnected", { kind: "user_machine" })).toBe("Disconnected a machine")

  // Their own account needs no name, unless the sentence waits for it.
  expect(said("signed in", { kind: "user", id: "me", name: "a@example.test" })).toBe("Signed in")
  expect(said("rotated the key that signs SSH logins of", { kind: "account", id: "me", name: "a@example.test" })).toBe(
    "Rotated the key that signs SSH logins of a@example.test",
  )
})

test("a connection's title says what was reached", () => {
  const flow = (target: string, machine_name = "homelab") =>
    ({ protocol: "private_tcp", destination: { machine_id: "m1", machine_name, target } }) as Flow
  expect(flowTitle(flow("5432"))).toBe("Private TCP to 5432 on homelab")
  expect(flowTitle(flow(""))).toBe("Private TCP to homelab")
  expect(flowTitle(flow("", ""))).toBe("Private TCP to a removed machine")
})
