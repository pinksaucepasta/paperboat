"use client"

import { useQueryClient } from "@tanstack/react-query"
import { operatorAction, useApiQuery, useCan, type Schemas } from "@/lib/api"
import { settling, type Role, type Selfhost, type Server } from "@/lib/selfhost"

export const serverPath = (serverId: string) => `/v1/admin/selfhost/servers/${encodeURIComponent(serverId)}`

const act = <T,>(method: "POST" | "PATCH", path: string, target: string, body: object) =>
  operatorAction<T>(method, path, { target, key: crypto.randomUUID() }, body)

/** Every node for everyone that was added with its install command, of every region. */
export const useSelfhostServers = () =>
  useApiQuery<Schemas["SelfhostServer"][]>(["selfhost", "servers"], "/v1/admin/selfhost/servers", (servers) =>
    servers?.some(settling) ? 3000 : 10_000,
  )

/** What takes over, or that nothing does, before a job is switched off: the other nodes of the region. */
function useOutage(server: Server, servers: Server[]) {
  return (role: Role) => {
    if (!server[role].on) return undefined
    const others = servers.filter(
      (o) => o.server_id !== server.server_id && o.region === server.region && o[role].on && o[role].ready,
    )
    const does = role === "tunnels" ? "serves tunnels" : "runs the relay"
    return others.length > 0
      ? `The region’s other nodes take over. Its work moves to them first.`
      : `No other node of this region ${does}.`
  }
}

/** Nodes for everyone, for the pages shared with the console. */
export function useSelfhost(): Selfhost {
  const client = useQueryClient()
  return {
    manage: useCan("admin"),
    useServers: () => useSelfhostServers().data,
    usePorts: () =>
      useApiQuery<Schemas["SelfhostServerPort"][]>(
        ["selfhost", "ports"],
        "/v1/admin/selfhost/ports",
        undefined,
        Infinity,
      ).data,
    useJoin: (id) =>
      useApiQuery<Schemas["SelfhostJoin"]>(
        ["selfhost", "joins", id],
        `/v1/admin/selfhost/joins/${encodeURIComponent(id)}`,
        (join) => (join?.server_id ? 0 : 3000),
      ).data,
    useOutage,
    createJoin: (input) => act<Schemas["SelfhostJoin"]>("POST", "/v1/admin/selfhost/joins", input.region, input),
    change: (server, change) => act("PATCH", serverPath(server.server_id), server.server_id, change),
    checkPorts: (server) => act("POST", `${serverPath(server.server_id)}/port-check`, server.server_id, {}),
    update: (server) => act("POST", `${serverPath(server.server_id)}/update`, server.server_id, {}),
    refresh: () => client.invalidateQueries(),
  }
}
