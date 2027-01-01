import type { components, paths } from "@/lib/api-schema"

/** Server schemas, generated from server/docs/openapi.json (`bun run api:types`). */
export type Schemas = components["schemas"]

/** The `data` of a path's successful JSON response, as the server documents it. */
export type Data<
  P extends keyof paths,
  M extends "get" | "post" | "put" | "patch" | "delete" = "get",
> = paths[P][M] extends {
  responses: infer R
}
  ? R extends { 200: { content: { "application/json": { data?: infer T } } } }
    ? NonNullable<T>
    : R extends { 201: { content: { "application/json": { data?: infer T } } } }
      ? NonNullable<T>
      : never
  : never
