"use client"

import { useQuery, type QueryKey, type UseQueryResult } from "@tanstack/react-query"
import { ApiError } from "@/lib/api-error"
import type { components, paths } from "@/lib/api-schema"
import { withDeadline } from "@/lib/deadline"
import { isSupportReference, type ServerTrace } from "@/lib/error-reference"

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

const readTimeoutMs = 30_000

/** The server's support reference for an answer: its body's, else its header's, whichever is in the reference form; the request id and any other text are dropped, never shown as one. */
function traceOf(response: Response, error?: { support_reference?: string }): ServerTrace {
  return { reference: [error?.support_reference, response.headers.get("support-reference")].find(isSupportReference) }
}

/** GET a control-plane path through the panel's relay; failures are ApiErrors with a reference. */
export async function api<T>(path: string, signal?: AbortSignal): Promise<T> {
  let response: Response
  try {
    response = await fetch(`/api${path}`, {
      signal: withDeadline(signal, readTimeoutMs),
      headers: { accept: "application/json" },
    })
  } catch (error) {
    if (error instanceof DOMException && error.name === "AbortError") throw error
    const timeout = error instanceof DOMException && error.name === "TimeoutError"
    throw new ApiError(
      0,
      timeout ? "timeout" : "network",
      timeout ? "The server took too long to answer." : "Couldn’t reach the panel server.",
    )
  }
  if (!response.ok) {
    let code = "error"
    let message = `The server answered ${response.status}.`
    try {
      const body = (await response.json()) as {
        error?: { code?: string; message?: string; support_reference?: string }
      }
      code = body.error?.code ?? code
      message = body.error?.message ?? message
      throw new ApiError(response.status, code, message, undefined, undefined, traceOf(response, body.error))
    } catch (error) {
      if (error instanceof ApiError) throw error
      throw new ApiError(response.status, code, message, undefined, undefined, traceOf(response))
    }
  }
  const body = (await response.json().catch(() => {
    throw new ApiError(
      response.status,
      "invalid_response",
      "The server's answer couldn’t be read.",
      undefined,
      undefined,
      traceOf(response),
    )
  })) as { data: T }
  return body.data
}

export function useApiQuery<T>(
  key: QueryKey,
  path: string | null,
  refetchMs?: number | ((data: T | undefined) => number),
  staleMs?: number,
): UseQueryResult<T, ApiError> {
  return useQuery<T, ApiError>({
    ...(staleMs !== undefined && { staleTime: staleMs }),
    queryKey: key,
    queryFn: ({ signal }) => api<T>(path as string, signal),
    enabled: path !== null,
    refetchInterval: typeof refetchMs === "function" ? (query) => refetchMs(query.state.data) : refetchMs,
  })
}

type Envelope<T> = { data?: T; error?: { code?: string; message?: string; support_reference?: string } }

/** Send JSON through the relay (sign-in, MFA, operator actions); failures are ApiErrors with a reference. */
export async function send<T>(
  method: "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  body?: unknown,
  headers: Record<string, string> = {},
): Promise<T> {
  let response: Response
  try {
    response = await fetch(`/api${path}`, {
      method,
      headers: { "content-type": "application/json", accept: "application/json", ...headers },
      body: body === undefined ? undefined : JSON.stringify(body),
    })
  } catch {
    throw new ApiError(
      0,
      "network",
      "Couldn’t reach the panel server. Check the target before retrying: the action may have been applied.",
    )
  }
  if (response.status === 204) return undefined as T
  const parsed = (await response.json().catch(() => ({}))) as Envelope<T>
  if (!response.ok) {
    throw new ApiError(
      response.status,
      parsed.error?.code ?? "error",
      parsed.error?.message ?? `The server answered ${response.status}.`,
      undefined,
      undefined,
      traceOf(response, parsed.error),
    )
  }
  return parsed.data as T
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
  operatorAction<T>(method, path, { target, key: crypto.randomUUID() }, body)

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
