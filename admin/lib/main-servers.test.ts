import { expect, test } from "bun:test"
import type { components } from "@/lib/api-schema"
import { fullestDisk, machineProblemState, serviceMachines, type ServicePart } from "./main-servers"

type Machine = components["schemas"]["MainServer"]
type OpenProblem = Machine["open_problems"][number]

const machine = (over: Partial<Machine> & Pick<Machine, "machine_id" | "name" | "parts">): Machine => ({
  version: "2026.12.24.1",
  address: "203.0.113.10",
  silent: false,
  disks: [],
  certificates: [],
  problems: over.open_problems?.length ?? 0,
  open_problems: [],
  ...over,
})

const problem = (over: Partial<OpenProblem> & Pick<OpenProblem, "problem_id" | "title" | "level">): OpenProblem => ({
  key: over.problem_id,
  detail: "Machine.",
  since: "2026-12-29T10:00:00Z",
  ...over,
})

const serverRow = (over: Partial<ServicePart> = {}): ServicePart => ({
  key: "server",
  name: "Server",
  note: "2026.12.24.1",
  state: "Running",
  tone: "ok",
  href: "/servers",
  ...over,
})

test("a machine shows its fullest disk", () => {
  expect(
    fullestDisk([
      { path: "/", used_bytes: 41, bytes: 100 },
      { path: "/var", used_bytes: 63, bytes: 100 },
    ]),
  ).toBe("63%")
  expect(fullestDisk([{ path: "/", used_bytes: 0, bytes: 0 }])).toBe("Unknown")
  expect(fullestDisk([])).toBe("Unknown")
})

test("one healthy machine running every part yields one row with every part but the node", () => {
  const rows = serviceMachines(
    {
      machines: [
        machine({
          machine_id: "m_1",
          name: "anvit",
          parts: ["watcher", "storage", "server", "node", "database", "console", "admin"],
        }),
      ],
      elsewhere: [],
    },
    serverRow(),
  )
  expect(rows).toEqual([
    {
      key: "m_1",
      name: "anvit",
      note: "Server, database, console, admin panel, file storage, watcher",
      state: "Running",
      tone: "ok",
      href: "/servers?machine=m_1",
    },
  ])
})

test("a silent machine says Not answering, and watcher-only or node-only machines are omitted", () => {
  const rows = serviceMachines(
    {
      machines: [
        machine({
          machine_id: "m_1",
          name: "anvit",
          parts: ["server", "database"],
          silent: true,
          open_problems: [problem({ problem_id: "p1", title: "anvit disk is 93% full", level: "today" })],
        }),
        machine({ machine_id: "m_watch", name: "watch-1", parts: ["watcher"] }),
        machine({ machine_id: "m_node", name: "edge-1", parts: ["node"] }),
      ],
      elsewhere: [],
    },
    serverRow({ state: "Not ready", tone: "now" }),
  )
  expect(rows).toEqual([
    {
      key: "m_1",
      name: "anvit",
      note: "Server, database",
      state: "Not answering",
      tone: "now",
      href: "/servers?machine=m_1",
    },
  ])
})

test("a machine with one problem shows its title and level", () => {
  const rows = serviceMachines(
    {
      machines: [
        machine({
          machine_id: "m_1",
          name: "anvit",
          parts: ["server", "database", "console", "admin", "storage"],
          open_problems: [problem({ problem_id: "p1", title: "anvit disk is 93% full", level: "today" })],
        }),
      ],
      elsewhere: [],
    },
    serverRow(),
  )
  expect(rows).toEqual([
    {
      key: "m_1",
      name: "anvit",
      note: "Server, database, console, admin panel, file storage",
      state: "anvit disk is 93% full",
      tone: "today",
      href: "/servers?machine=m_1",
    },
  ])
})

test("several problems pick the worst level and append how many more", () => {
  const pLater = problem({ problem_id: "p1", title: "anvit memory is over 85%", level: "later" })
  const pNow = problem({ problem_id: "p2", title: "Backups are failing", level: "now" })
  const pToday = problem({ problem_id: "p3", title: "anvit disk is 82% full", level: "today" })
  expect(machineProblemState([])).toBeUndefined()
  expect(machineProblemState([pLater, pNow, pToday])).toEqual({
    state: "Backups are failing, +2 more",
    tone: "now",
  })
  const rows = serviceMachines(
    {
      machines: [
        machine({
          machine_id: "m_1",
          name: "anvit",
          parts: ["server", "database"],
          open_problems: [pLater, pToday],
        }),
      ],
      elsewhere: [],
    },
    serverRow(),
  )
  expect(rows[0]?.state).toBe("anvit disk is 82% full, +1 more")
  expect(rows[0]?.tone).toBe("today")
})

test("external database and storage keep their own rows and report reachability", () => {
  const rows = serviceMachines(
    {
      machines: [machine({ machine_id: "m_web", name: "web-1", parts: ["console"] })],
      elsewhere: [
        { kind: "database", address: "db.example.test:5432", reachable: true },
        { kind: "storage", address: "s3.example.test", reachable: false },
      ],
    },
    serverRow(),
  )
  expect(rows).toEqual([
    serverRow(),
    {
      key: "m_web",
      name: "web-1",
      note: "Console",
      state: "Running",
      tone: "ok",
      href: "/servers?machine=m_web",
    },
    {
      key: "elsewhere:database",
      name: "Database",
      note: "db.example.test:5432",
      state: "Reachable",
      tone: "ok",
      href: "/servers",
    },
    {
      key: "elsewhere:storage",
      name: "File storage",
      note: "s3.example.test",
      state: "Not reachable",
      tone: "now",
      href: "/servers",
    },
  ])
})

test("a server that is not ready keeps saying so", () => {
  const rows = serviceMachines(
    {
      machines: [
        machine({
          machine_id: "m_1",
          name: "anvit",
          parts: ["server", "database"],
          open_problems: [problem({ problem_id: "p1", title: "anvit disk is 82% full", level: "today" })],
        }),
      ],
      elsewhere: [],
    },
    serverRow({ state: "Not ready", tone: "now" }),
  )
  expect(rows).toEqual([
    {
      key: "m_1",
      name: "anvit",
      note: "Server, database",
      state: "Not ready",
      tone: "now",
      href: "/servers?machine=m_1",
    },
  ])
})
