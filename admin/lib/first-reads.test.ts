import { expect, test } from "bun:test"
import type { Operator } from "@/lib/api"
import { firstReads } from "@/lib/first-reads"

const as = (role: string, features = ["billing"]) => ({ role, features }) as Operator
const bar = "/v1/admin/maintenance"
const all = (page: string, operator: Operator) => firstReads(page, operator).map((read) => read.path)
const paths = (page: string, operator: Operator) => all(page, operator).filter((path) => path !== bar)

test("the server reads ahead only what the page asks and the role may see", () => {
  expect(paths("/users/usr_1", as("admin"))).toEqual([
    "/v1/admin/accounts/usr_1",
    "/v1/admin/billing/workspaces/personal%3Ausr_1/entitlements",
    "/v1/admin/billing/workspace-operations?state=uncertain&limit=20&workspace=personal%3Ausr_1",
  ])
  expect(paths("/teams/team_1?tab=members", as("support"))).toEqual(["/v1/admin/teams/team_1"])
  // A server that sells nothing is never asked about plans.
  expect(paths("/users/usr_1", as("admin", []))).toEqual(["/v1/admin/accounts/usr_1"])
  expect(paths("/overview?tab=problems", as("support"))).toEqual([])
  expect(paths("/settings?tab=updates", as("billing"))).toEqual([])
  // Whether the list of allowed emails is there at all.
  expect(paths("/settings?tab=sign-in", as("admin", ["own_accounts"]))).toEqual(["/v1/admin/settings/sign-in"])
  expect(paths("/settings?tab=sign-in", as("admin"))).toEqual([])
  expect(paths("/settings?tab=sign-in", as("support", ["own_accounts"]))).toEqual([])
  expect(paths("/users", as("admin"))).toEqual([])
  expect(paths("/users/%E0", as("admin"))).toEqual([])
  // The maintenance switch, for those who may read it.
  expect(all("/users", as("admin"))).toEqual([bar])
  expect(all("/users", as("support"))).toEqual([])
})
