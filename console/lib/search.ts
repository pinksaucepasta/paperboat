import { keepPreviousData, queryOptions } from "@tanstack/react-query"
import { api, ApiError, type Data } from "@/lib/api"

export type SearchGroup = Data<"/v1/search">["groups"][number]
export type SearchType = SearchGroup["type"]
export type SearchItem = SearchGroup["items"][number]

/** GET /v1/search: every type in one request, a few of each; `types` narrows it, `limit` widens it. */
export const searchQuery = (workspace: string, q: string, types: SearchType[] = [], limit = 5) =>
  queryOptions({
    queryKey: ["search", workspace, q, types, limit],
    queryFn: ({ signal }) =>
      api<Data<"/v1/search">>(
        `search?${new URLSearchParams({
          workspace,
          ...(q && { q }),
          ...(types.length > 0 && { type: types.join(",") }),
          limit: String(limit),
        })}`,
        { signal },
      ),
    enabled: Boolean(workspace) && (q !== "" || types.length > 0),
    // The last answer stays (narrowed to the new text by the palette) until the next one is here.
    placeholderData: keepPreviousData,
    staleTime: 15_000,
    // Too many searches: wait as long as the server says and ask again, still "Searching…" to the person.
    retry: (failures, error) => failures < 3 && error instanceof ApiError && error.status === 429,
    retryDelay: (_, error) => (error instanceof ApiError && error.retryAfterMs) || 1000,
  })

const id = encodeURIComponent

/** The page a search result opens. */
export function searchHref(type: SearchType, item: Pick<SearchItem, "id" | "name">): string {
  switch (type) {
    case "machine":
      return `/machines/${id(item.id)}`
    case "phone":
      return `/apps/${id(item.id)}`
    case "terminal":
      return `/terminals/${id(item.id)}`
    case "preview":
      return `/previews/${id(item.id)}`
    case "tunnel":
      return `/tunnels/${id(item.id)}`
    case "domain":
      return "/network/domains#domains"
    // The server's name for a service. The list is narrowed to it, so its panel opens wherever it is paged.
    case "port_name":
      return `/?tab=services&q=${id(item.name)}&service=${id(item.id)}`
    case "recording":
      return `/recordings/${id(item.id)}`
    case "recipe":
      return `/recipes/${id(item.name)}`
    case "api_token":
      return `/settings/api-tokens?q=${id(item.name)}`
    case "member":
      return `/team?q=${id(item.name)}`
  }
}

/** Whether every word typed is in the text: "wsl home" finds "home-wsl". */
export function matches(text: string, typed: string): boolean {
  const lower = text.toLowerCase()
  return typed
    .toLowerCase()
    .split(/\s+/)
    .every((word) => lower.includes(word))
}
