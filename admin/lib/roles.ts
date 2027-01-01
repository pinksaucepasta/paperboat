import type { Operator } from "@/lib/api"

export type Role = Operator["role"]

/** The roles that may do what, as the server decides it; here they only hide what would be refused. */
export const can = {
  admin: ["admin"],
  people: ["admin", "support", "billing"],
  billing: ["admin", "billing"],
  operate: ["admin", "operations"],
} satisfies Record<string, Role[]>
