import { expect, test } from "bun:test"
import { installCommand, installerFrom, installerOf, nameTakenProblem } from "@/lib/enrollment"

const url = { url: "https://get.example.test", variables: [] }

test("the install address comes from the server's bootstrap command", () => {
  expect(installerFrom("curl -fsSL https://get.example.test | sh")).toEqual(url)
  expect(installerFrom(undefined)).toBeUndefined()
})

test("an own server's address and version go with every install line", () => {
  const own = installerFrom(
    "curl -fsSL https://get.example.test | PB_SERVER='https://api.boat.example' PB_VERSION='2026.12.24.1' sh",
  )!
  expect(installCommand(own, "posix", "TOKEN")).toBe(
    "curl -fsSL https://get.example.test | PB_SERVER='https://api.boat.example' PB_VERSION='2026.12.24.1' PB_TOKEN='TOKEN' sh",
  )
  expect(installCommand(own, "powershell")).toBe(
    "$env:PB_SERVER='https://api.boat.example'; $env:PB_VERSION='2026.12.24.1'; irm https://get.example.test | iex",
  )
  const config = {
    installer_base_url: "https://get.example.test/",
    installer_server_url: "https://api.boat.example",
    installer_version: "2026.12.24.1",
  }
  expect(installerOf(config as Parameters<typeof installerOf>[0])).toEqual(own)
})

test("one address for both shells, with the token in the installer's environment", () => {
  expect(installCommand(url, "posix")).toBe("curl -fsSL https://get.example.test | sh")
  expect(installCommand(url, "powershell")).toBe("irm https://get.example.test | iex")
  expect(installCommand(url, "posix", "TOKEN", "studio")).toBe(
    "curl -fsSL https://get.example.test | PB_TOKEN='TOKEN' PB_NAME='studio' sh",
  )
  expect(installCommand(url, "powershell", "TOKEN")).toBe("$env:PB_TOKEN='TOKEN'; irm https://get.example.test | iex")
  // A name without a token has nothing to attach to, and the token never goes in the address.
  expect(installCommand(url, "posix", undefined, "studio")).toBe("curl -fsSL https://get.example.test | sh")
  expect(installCommand(url, "posix", "TOKEN")).not.toContain("?p=")
})

test("a name another machine in the workspace has is refused, ignoring case and spaces", () => {
  const machines = [{ alias: "Studio" }, { alias: "laptop" }]
  expect(nameTakenProblem("studio", machines, "Personal")).toBe(
    "A machine named studio already exists in Personal. Choose another name.",
  )
  expect(nameTakenProblem(" LAPTOP ", machines, "Personal")).toContain("laptop already exists")
  expect(nameTakenProblem("desk", machines, "Personal")).toBeUndefined()
  expect(nameTakenProblem("", machines, "Personal")).toBeUndefined()
  expect(nameTakenProblem("studio", undefined, "Personal")).toBeUndefined()
})

test("a service's short name is refused too, and said to be a service", () => {
  const services = [
    { name: "orange", scope: "top_level" },
    { name: "nas", scope: "machine" },
  ]
  expect(nameTakenProblem("orange", [], "Personal", services)).toBe(
    "A service named orange already exists in Personal. Choose another name.",
  )
  expect(nameTakenProblem("nas", [], "Personal", services)).toBeUndefined()
})

test("switching workspace re-evaluates the name against that workspace's machines", () => {
  const personal = [{ alias: "studio" }]
  const team = [{ alias: "build" }]
  expect(nameTakenProblem("studio", personal, "Personal")).toBeDefined()
  expect(nameTakenProblem("studio", team, "Acme")).toBeUndefined()
  expect(nameTakenProblem("build", team, "Acme")).toContain("already exists in Acme")
})

test("a taken name offers no command; a free one does", () => {
  const offered = (name: string) =>
    nameTakenProblem(name, [{ alias: "studio" }], "Personal") ? undefined : installCommand(url, "posix", "TOKEN", name)
  expect(offered("studio")).toBeUndefined()
  expect(offered("desk")).toContain("PB_NAME='desk'")
})
