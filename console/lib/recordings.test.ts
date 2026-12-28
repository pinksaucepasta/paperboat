import { expect, test } from "bun:test"
import {
  convertBytes,
  formatClock,
  formatDuration,
  parseCast,
  playerClock,
  playerKey,
  recordingControlSentence,
  recordingNeedsAdmin,
  recordingNeedsEnv,
  recordingNeedsViewerEnv,
  recordingNeedsViewer,
  recordingScope,
  recordingsPoll,
  recordingsQuery,
  recordingWorkspaceFor,
  recordsSessions,
  SegmentFramer,
  skipPause,
  startRecording,
  toBase64,
} from "@/lib/recordings"
import { ApiError } from "@/lib/api"
import { sampleFor } from "@/lib/api-sample"

test("an asciicast v2 recording parses into timed output and resize events", () => {
  const cast = parseCast(
    [
      JSON.stringify({ version: 2, width: 80, height: 24, timestamp: 1700000000, paperboat: { recording: "rec_x" } }),
      JSON.stringify([0.5, "o", "hello"]),
      JSON.stringify([1.25, "r", "100x30"]),
      JSON.stringify([2, "i", "typed"]),
      "",
    ].join("\n"),
  )
  expect(cast).toEqual({
    width: 80,
    height: 24,
    started: 1700000000000,
    duration: 1.25,
    events: [
      { time: 0.5, code: "o", data: "hello" },
      { time: 1.25, code: "r", data: "100x30" },
    ],
  })
  expect(() => parseCast(JSON.stringify({ version: 1, width: 80, height: 24 }))).toThrow()
})

test("durations and the player clock read naturally", () => {
  expect(formatDuration(12)).toBe("12s")
  expect(formatDuration(245)).toBe("4m 05s")
  expect(formatDuration(3725)).toBe("1h 02m")
  expect(formatClock(245)).toBe("4:05")
  expect(formatClock(3725)).toBe("1:02:05")
  // A recording of a few keystrokes lasts under a second: it still has a length, and its end reads as the end.
  expect(playerClock(0, 0.69)).toBe("0:00 / 0:01")
  expect(playerClock(0.69, 0.69)).toBe("0:01 / 0:01")
  expect(playerClock(61.2, 245.5)).toBe("1:01 / 4:06")
  expect(playerClock(0, 0)).toBe("0:00 / 0:00")
})

test("the segment framer splits length-prefixed files across frames and refuses gaps", () => {
  const file = (n: number, fill: number) => {
    const out = new Uint8Array(4 + n)
    new DataView(out.buffer).setUint32(0, n)
    out.fill(fill, 4)
    return out
  }
  const stream = new Uint8Array([...file(3, 1), ...file(5, 2)])
  const framer = new SegmentFramer()
  expect(framer.push(0, stream.slice(0, 6))).toEqual([])
  expect(framer.pending).toBe(true)
  const done = framer.push(6, stream.slice(6))
  expect(done.map((f) => Array.from(f))).toEqual([
    [1, 1, 1],
    [2, 2, 2, 2, 2],
  ])
  expect(framer.pending).toBe(false)
  expect(() => framer.push(0, stream)).toThrow()
  expect(toBase64(new Uint8Array([255, 0, 1]))).toBe("/wAB")
})

test("byte fields convert between the server's base64 and the vault's base64url, other strings untouched", () => {
  const server = {
    team_id: "t+/",
    viewers: [{ account_id: "a", sharing_public_key: "+/8=" }],
    viewer_key: { generation: 1, sealed: "ab+/" },
  }
  const vault = convertBytes(server, "url")
  expect(vault).toEqual({
    team_id: "t+/",
    viewers: [{ account_id: "a", sharing_public_key: "-_8" }],
    viewer_key: { generation: 1, sealed: "ab-_" },
  })
  expect(convertBytes(vault, "std")).toEqual(server)
})

test("the personal workspace's key is sealed under its owner's scope, a team's under its id", () => {
  expect(recordingScope("personal", [{ account_id: "user_1" }])).toBe("personal:user_1")
  expect(recordingScope("acme", [{ account_id: "user_1" }])).toBe("acme")
})

test("recordsSessions reads the parsed policy, not its text", () => {
  // A comment holding "]" inside the allow array, a trailing comma and allow written first: a text match on
  // \`"allow": [ ... "record"\` stops at that "]" and misses it.
  const odd = `{
    "rules": [{ "allow": [
      "ssh", // see [docs]
      "record"
    ], "dst": ["machine:*"], "src": ["*"], },],
  }`
  expect(recordsSessions(odd)).toBe(true)
  // A commented-out rule and a deny are not rules that record; the old text match took the comment for one.
  expect(
    recordsSessions(`{
    // "allow": ["record"]
    "rules": [{"src": ["*"], "dst": ["machine:*"], "deny": ["record"]}]
  }`),
  ).toBe(false)
  expect(recordsSessions(`{"rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["recording_view"]}]}`)).toBe(false)
})

test("starting a recording with no ENV vault refuses with the ENV sentence and makes no key", async () => {
  const realFetch = globalThis.fetch
  const requests: string[] = []
  let me = "usr_1"
  // The team has no recording key and its one viewer has no ENV vault, so the key cannot be made.
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    requests.push(`${init?.method ?? "GET"} ${String(input)}`)
    if (String(input).endsWith("/me")) return Response.json({ data: sampleFor("GET /v1/me", { id: me }) })
    return new Response(
      JSON.stringify({ data: { key: null, can_create: true, viewers: [{ account_id: "usr_1", has_grant: false }] } }),
      { status: 200, headers: { "content-type": "application/json" } },
    )
  }) as typeof fetch
  try {
    await expect(startRecording(async () => "recording_key_unavailable", "team-1")).rejects.toThrow(recordingNeedsEnv)
    // Somebody else's password would be needed: choosing one here would not help.
    me = "usr_2"
    await expect(startRecording(async () => "recording_key_unavailable", "team-1")).rejects.toThrow(
      recordingNeedsViewerEnv,
    )
    expect(requests.every((request) => request.startsWith("GET "))).toBe(true)
  } finally {
    globalThis.fetch = realFetch
  }
})

test("a team where nobody may replay says so, not that ENV is missing", async () => {
  const realFetch = globalThis.fetch
  globalThis.fetch = (async () =>
    Response.json({ data: { key: null, can_create: true, viewers: [] } })) as unknown as typeof fetch
  try {
    await expect(startRecording(async () => "recording_key_unavailable", "team-1")).rejects.toThrow(
      recordingNeedsViewer,
    )
  } finally {
    globalThis.fetch = realFetch
  }
})

test("a recording the machine accepts starts without making a key", async () => {
  const sent: string[] = []
  expect(await startRecording(async (action) => (sent.push(action), undefined), "team-1")).toBeUndefined()
  expect(sent).toEqual(["record-start"])
})

// L11 exec recording: the kind filter is the server's (the list pages there), and each kind caches apart.
test("the recordings query asks the server for one kind and keys it apart", async () => {
  const realFetch = globalThis.fetch
  const urls: string[] = []
  globalThis.fetch = (async (url: string) => {
    urls.push(String(url))
    return Response.json({
      data: { items: [], total: 0, pagination: { limit: 50, offset: 50, total: 0, next_offset: null } },
    })
  }) as unknown as typeof fetch
  try {
    for (const kind of [undefined, "exec", "deleted"] as const) {
      const options = recordingsQuery("t1", "m1", 2, kind)
      await (options.queryFn as (context: { signal: AbortSignal }) => Promise<unknown>)({
        signal: new AbortController().signal,
      })
    }
  } finally {
    globalThis.fetch = realFetch
  }
  expect(urls).toEqual([
    "/api/v1/teams/t1/recordings?limit=50&offset=50&machine=m1",
    "/api/v1/teams/t1/recordings?limit=50&offset=50&machine=m1&kind=exec",
    "/api/v1/teams/t1/recordings?limit=50&offset=50&machine=m1&deleted=true",
  ])
  expect(recordingsQuery("t1", "m1", 2).queryKey).not.toEqual(recordingsQuery("t1", "m1", 2, "exec").queryKey)
})

test("the recordings list refreshes every 3 s while one is recording, else every 15 s", () => {
  expect(recordingsPoll(undefined)).toBe(15_000)
  expect(recordingsPoll([])).toBe(15_000)
  expect(recordingsPoll([{ state: "ended" }])).toBe(15_000)
  expect(recordingsPoll([{ state: "ended" }, { state: "recording" }])).toBe(3_000)
})

// P-12: the machine records under recording_team (server MachinePolicy); the console must make or use that same key.
test("a personal machine shared into a team records with the team's key, not a personal one", () => {
  expect(recordingWorkspaceFor({ owner_account: "acct-me", recording_team_id: "team-1" }, "acct-me")).toBe("team-1")
  expect(recordingWorkspaceFor({ owner_account: "acct-me" }, "acct-me")).toBe("personal")
  expect(recordingWorkspaceFor({ owner_team_id: "team-2" }, "acct-me")).toBe("team-2")
  // Someone else's personal machine: only its owner can make that key.
  expect(recordingWorkspaceFor({ owner_account: "acct-other" }, "acct-me")).toBeUndefined()
  expect(recordingWorkspaceFor({ owner_account: "acct-me", recording_team_id: "team-1" }, undefined)).toBeUndefined()
  expect(recordingWorkspaceFor(undefined, "acct-me")).toBeUndefined()
})

test("a member who cannot make the team's first key is told who can", async () => {
  // The server refuses a plain member the team's first key (security admins only): recording_forbidden.
  const refused = async () => {
    throw new ApiError(403, "recording_forbidden", "The team's policy does not let you do this.")
  }
  await expect(startRecording(async () => "recording_key_unavailable", "team-1", refused)).rejects.toThrow(
    recordingNeedsAdmin,
  )
})

test("a team whose key cannot be read (suspended) answers with the machine's refusal", async () => {
  const gone = async () => {
    throw new ApiError(404, "recording_not_found", "The recording or team is unavailable.")
  }
  expect(await startRecording(async () => "recording_key_unavailable", "team-1", gone)).toBe(
    "recording_key_unavailable",
  )
})

test("each refusal of the machine has its own sentence, and a personal machine's never names a team", async () => {
  const codes = [
    "recording_unavailable",
    "recording_storage_failed",
    "recording_policy_pending",
    "recording_off",
    "recording_key_unverified",
    "recording_owner_only",
    "recording_forbidden",
    "team_plan_required",
    "recording_key_unavailable",
  ]
  const sentences = codes.map(recordingControlSentence)
  expect(new Set(sentences).size).toBe(codes.length)
  for (const code of [
    "recording_unavailable",
    "recording_storage_failed",
    "recording_policy_pending",
    "recording_key_unverified",
    "recording_owner_only",
    "recording_key_unavailable",
  ])
    expect(recordingControlSentence(code)).not.toMatch(/team/i)
  // A refusal no key can fix is answered as it is.
  const ensure = async () => {
    throw new Error("asked for a key")
  }
  expect(await startRecording(async () => "recording_owner_only", "team-1", ensure)).toBe("recording_owner_only")
  await expect(startRecording(async () => "recording_key_unavailable", undefined, ensure)).rejects.toThrow(
    recordingNeedsAdmin,
  )
})

test("asking to record a terminal that is already recorded is no error", async () => {
  expect(await startRecording(async () => "recording_active", "team-1")).toBeUndefined()
})

test("a replay skips what is left of a pause after two seconds", () => {
  const events = [1, 2, 60, 61].map((time) => ({ time, code: "o" as const, data: "x" }))
  expect(skipPause(events, 2, 3.9)).toBe(3.9)
  expect(skipPause(events, 2, 4)).toBe(60)
  expect(skipPause(events, 3, 60.5)).toBe(60.5)
  expect(skipPause([{ time: 30, code: "o", data: "x" }], 0, 2)).toBe(30) // a pause at the start
  expect(skipPause(events, 4, 90)).toBe(90) // nothing follows
})

test("the player's keys, and where they are left alone", () => {
  const press = (key: string, inside: string[] = [], more = {}) =>
    playerKey({
      key,
      target: { closest: (where: string) => (inside.some((one) => where.includes(one)) ? {} : null) },
      ...more,
    } as unknown as KeyboardEvent)
  expect(press(" ")).toEqual({ toggle: true })
  expect(press("ArrowLeft")).toEqual({ move: -5 })
  expect(press("ArrowRight", ["button"])).toEqual({ move: 5 })
  expect(press(">")).toEqual({ faster: true })
  expect(press("<")).toEqual({ faster: false })
  expect(press(" ", ["button"])).toBeUndefined() // the button acts itself
  expect(press(" ", [], { repeat: true })).toBeUndefined()
  expect(press("ArrowRight", ["textarea"])).toBeUndefined()
  expect(press("ArrowRight", ['[role="group"]'])).toBeUndefined() // the speed buttons move between themselves
  expect(press("ArrowRight", ["textarea", ".terminal-host", '[role="group"]'])).toEqual({ move: 5 }) // the picture was clicked
  expect(press(" ", ['[role="dialog"]'])).toBeUndefined()
  expect(press("ArrowRight", [], { metaKey: true })).toBeUndefined()
  expect(press("a")).toBeUndefined()
})
