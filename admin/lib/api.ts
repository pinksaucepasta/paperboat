"use client"

import { useQuery, useQueryClient, type QueryKey, type UseQueryResult } from "@tanstack/react-query"
import { ApiError } from "@/lib/api-error"
import { noteBuildHeader } from "@/lib/app-version"
import type { components, paths } from "@/lib/api-schema"
import { traceFrom } from "@/lib/error-reference"
import { answered, bounded, idempotencyKey, readAnswer, refusal, type Answer } from "@/lib/request"

/** Server schemas, generated from server/docs/openapi.json (`bun run api:types`). */
export type Schemas = components["schemas"]

/** The `data` of a path's successful JSON response, as the server documents it. */
export type Data<P extends keyof paths> = paths[P] extends { get: { responses: infer R } }
  ? R extends { 200: { content: { "application/json": { data?: infer T } } } }
    ? NonNullable<T>
    : never
  : never

/** What `/v1/operator/me` says about the signed-in operator. */
export type Operator = Data<"/v1/operator/me">
export type MfaState = Operator["mfa"]

export { ApiError }

/** Asks the panel's relay; `unreached` is what the page says when it gets no answer. */
const ask = (path: string, init: RequestInit, unreached: string) =>
  answered({ timeout: "The server took too long to answer.", network: unreached }, async () => {
    const response = await fetch(`/api${path}`, bounded(init))
    noteBuildHeader(response)
    return response
  })

const refused = (response: Response, body: Answer<unknown> | null) =>
  refusal(response, body?.error, { code: "error", message: "The server’s answer couldn’t be read. Try again." })

/** GET a control-plane path through the panel's relay; failures are ApiErrors with a reference. */
export async function api<T>(path: string, signal?: AbortSignal): Promise<T> {
  const response = await ask(
    path,
    { signal, headers: { accept: "application/json" } },
    "Couldn’t reach the panel server.",
  )
  const body = await readAnswer<T>(response)
  if (!response.ok) throw refused(response, body)
  if (!body)
    throw new ApiError(
      response.status,
      "invalid_response",
      "The server’s answer couldn’t be read. Try again.",
      undefined,
      undefined,
      traceFrom(response),
    )
  return body.data as T
}

/** Stops polling after a sign-in or permission refusal so an ended session does not keep hitting the admin API. */
export const pollInterval =
  <T>(refetchMs?: number | ((data: T | undefined) => number)) =>
  (query: { state: { data: T | undefined; error: ApiError | null } }): number | false => {
    const status = query.state.error?.status
    if (status === 401 || status === 403) return false
    return typeof refetchMs === "function" ? refetchMs(query.state.data) : (refetchMs ?? false)
  }

/** Re-checks `/v1/operator/me` when another admin request is refused for auth, so an expired session returns to sign-in. */
export function checkOperatorOnRefusal(
  client: { invalidateQueries: (filters: { queryKey: QueryKey }) => unknown },
  path: string | null,
  error: unknown,
) {
  if (path !== operatorQuery.path && error instanceof ApiError && (error.status === 401 || error.status === 403)) {
    void client.invalidateQueries({ queryKey: operatorQuery.key })
  }
}

export function useApiQuery<T>(
  key: QueryKey,
  path: string | null,
  refetchMs?: number | ((data: T | undefined) => number),
  staleMs?: number,
): UseQueryResult<T, ApiError> {
  const client = useQueryClient()
  return useQuery<T, ApiError>({
    ...(staleMs !== undefined && { staleTime: staleMs }),
    queryKey: key,
    queryFn: async ({ signal }) => {
      try {
        return await api<T>(path as string, signal)
      } catch (error) {
        checkOperatorOnRefusal(client, path, error)
        throw error
      }
    },
    enabled: path !== null,
    refetchInterval: pollInterval(refetchMs),
  })
}

/** Send JSON through the relay (sign-in, MFA, operator actions); failures are ApiErrors with a reference. */
export async function send<T>(
  method: "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  body?: unknown,
  headers: Record<string, string> = {},
): Promise<T> {
  const response = await ask(
    path,
    {
      method,
      headers: { "content-type": "application/json", accept: "application/json", ...headers },
      body: body === undefined ? undefined : JSON.stringify(body),
    },
    "Couldn’t reach the panel server. Check the target before retrying: the action may have been applied.",
  )
  if (response.status === 204) return undefined as T
  const answer = await readAnswer<T>(response)
  if (!response.ok) throw refused(response, answer)
  return answer?.data as T
}

export const post = <T>(path: string, body?: unknown) => send<T>("POST", path, body)

/** What an operator write names: the target it acts on, why in plain words, an own note where the reason goes to the customer, and the retry key. */
export type ActionHeaders = { target: string; reason?: string; note?: string; key: string }

/** An operator write. The reason is percent-encoded, because a header holds only ASCII; the note travels in the body. */
export const operatorAction = <T>(
  method: "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  h: ActionHeaders,
  body?: object,
) =>
  send<T>(method, path, h.note ? { ...body, note: h.note } : body, {
    "operator-target": h.target,
    "idempotency-key": h.key,
    ...(h.reason && { "operator-reason": encodeURIComponent(h.reason) }),
  })

/** An operator write of a page shared with the console, which has its own forms: nothing to explain, one try. */
export const act = <T>(method: "POST" | "PATCH" | "DELETE", path: string, target: string, body: object = {}) =>
  operatorAction<T>(method, path, { target, key: idempotencyKey() }, body)

export const operatorQuery = { key: ["operator"] as const, path: "/v1/operator/me" }

/** The signed-in operator (read by the shell); undefined while loading. Pages reuse it rather than ask again. */
export function useOperator(): Operator | undefined {
  return useApiQuery<Operator>(operatorQuery.key, operatorQuery.path, undefined, Infinity).data
}

export type Role = Operator["role"]

/** The roles that may do what, as the server decides it; here they only hide what would be refused. */
export const can = {
  admin: ["admin"],
  people: ["admin", "support", "billing"],
  billing: ["admin", "billing"],
  operate: ["admin", "operations"],
} satisfies Record<string, Role[]>

/** Whether the server has something for this part of the panel: a server someone runs themselves sells no plans, publishes no releases and has no status page. */
export function useFeature(name: Operator["features"][number]): boolean {
  return useOperator()?.features.includes(name) ?? false
}

/** Whether the signed-in operator's role may do it. Nobody can do billing on a server that sells nothing. */
export function useCan(what: keyof typeof can): boolean {
  const operator = useOperator()
  return (
    operator !== undefined &&
    (what !== "billing" || operator.features.includes("billing")) &&
    (can[what] as Role[]).includes(operator.role)
  )
}
