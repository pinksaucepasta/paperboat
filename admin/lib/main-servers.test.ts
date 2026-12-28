import { expect, test } from "bun:test"
import type { components } from "./api-schema"
import { fullestDisk, serviceParts, type ServicePart } from "./main-servers"

type Machine = components["schemas"]["MainServer"]

const machine = (over: Partial<Machine> & Pick<Machine, "machine_id" | "name" | "parts">): Machine => ({
  version: "2026.12.24.1",
  address: "203.0.113.10",
  silent: false,
  disks: [],
  certificates: [],
  problems: 0,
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

const mailRow = (over: Partial<ServicePart> = {}): ServicePart => ({
  key: "mail",
  name: "Mail",
  note: "No mail server is set",
  state: "Off",
  tone: "later",
  href: "/settings",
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

test("one machine running every part yields one row per part in order", () => {
  const rows = serviceParts(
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
    mailRow(),
  )
  expect(rows).toEqual([
    { key: "server", name: "Server", note: "anvit", state: "Running", tone: "ok", href: "/servers?machine=m_1" },
    { key: "database", name: "Database", note: "anvit", state: "Running", tone: "ok", href: "/servers?machine=m_1" },
    { key: "console", name: "Console", note: "anvit", state: "Running", tone: "ok", href: "/servers?machine=m_1" },
    { key: "admin", name: "Admin panel", note: "anvit", state: "Running", tone: "ok", href: "/servers?machine=m_1" },
    { key: "storage", name: "File storage", note: "anvit", state: "Running", tone: "ok", href: "/servers?machine=m_1" },
    mailRow(),
    { key: "watcher", name: "Watcher", note: "anvit", state: "Running", tone: "ok", href: "/servers?machine=m_1" },
  ])
})

test("a silent machine makes all its parts Not answering, and a shared part is bad if one machine is bad", () => {
  const rows = serviceParts(
    {
      machines: [
        machine({ machine_id: "m_ok", name: "alpha", parts: ["server", "watcher"] }),
        machine({ machine_id: "m_bad", name: "beta", parts: ["database", "watcher"], silent: true }),
      ],
      elsewhere: [],
    },
    serverRow({ state: "Not ready", tone: "now" }),
    mailRow({ note: undefined, state: "Running", tone: "ok" }),
  )
  expect(rows).toEqual([
    { key: "server", name: "Server", note: "alpha", state: "Not ready", tone: "now", href: "/servers?machine=m_ok" },
    {
      key: "database",
      name: "Database",
      note: "beta",
      state: "Not answering",
      tone: "now",
      href: "/servers?machine=m_bad",
    },
    mailRow({ note: undefined, state: "Running", tone: "ok" }),
    {
      key: "watcher",
      name: "Watcher",
      note: "alpha, beta",
      state: "Not answering",
      tone: "now",
      href: "/servers?machine=m_bad",
    },
  ])
})

test("parts elsewhere show their address, problems warn, and unknown parts are omitted", () => {
  const rows = serviceParts(
    {
      machines: [machine({ machine_id: "m_db", name: "db-1", parts: ["database"], problems: 1 })],
      elsewhere: [
        { kind: "database", address: "db.example.test:5432", reachable: true },
        { kind: "storage", address: "s3.example.test", reachable: false },
      ],
    },
    serverRow(),
    mailRow(),
  )
  expect(rows).toEqual([
    serverRow(),
    {
      key: "database",
      name: "Database",
      note: "db-1, db.example.test:5432",
      state: "Has a problem",
      tone: "today",
      href: "/servers?machine=m_db",
    },
    {
      key: "storage",
      name: "File storage",
      note: "s3.example.test",
      state: "Not answering",
      tone: "now",
      href: "/servers",
    },
    mailRow(),
  ])
})
