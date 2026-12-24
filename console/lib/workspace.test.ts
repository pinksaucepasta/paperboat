import { expect, test } from "bun:test"
import { afterSwitch } from "@/lib/workspace"

const go = (path: string) => afterSwitch(new URL(path, "https://console.example.test"))

test("a list keeps its tab and drops what belongs to the old workspace", () => {
  expect(go("/")).toBe("/")
  expect(go("/?tab=services&q=nas&service=svc1&page=3")).toBe("/?tab=services")
  expect(go("/terminals?machine=m1")).toBe("/terminals")
  expect(go("/terminals?view=recordings&machine=m1")).toBe("/terminals?view=recordings")
  expect(go("/team?team=acme&tab=security")).toBe("/team?tab=security")
  expect(go("/recipes/new?from=ci")).toBe("/recipes/new")
  expect(go("/account")).toBe("/account")
})

test("the page of one thing goes to its list", () => {
  expect(go("/machines/m1/terminals?page=2")).toBe("/")
  expect(go("/previews/p1/inspect")).toBe("/tunnels")
  expect(go("/tunnels/t1")).toBe("/tunnels")
  expect(go("/recordings/r1")).toBe("/terminals?view=recordings")
  expect(go("/recipes/ci/edit")).toBe("/recipes")
  expect(go("/recipes/newer")).toBe("/recipes")
  expect(go("/environment/vaults/deploy")).toBe("/environment/vaults")
  expect(go("/network/regions/home-lab")).toBe("/network/regions")
})

test("a link to the workspace it selects stays where it points", () => {
  const url = new URL("/machines/m1/services?workspace=acme", "https://console.example.test")
  expect(afterSwitch(url, "acme")).toBe("/machines/m1/services?workspace=acme")
  expect(afterSwitch(url, "globex")).toBe("/")
})
