import { expect, test } from "bun:test"
import type { Usage } from "@/lib/api"
import { usageRows } from "@/lib/usage-rows"

const edgePath = (upload_bytes: number, download_bytes: number) => ({
  mode: "edge" as const,
  hosting: "managed" as const,
  node_id: "edge_1",
  node_name: "edge-1",
  upload_bytes,
  download_bytes,
})

// The server's resource totals are the sum over all of its paths (detailQuery's selected), paths may be one page of them.
const resource = (over: Partial<Usage["resources"][number]>): Usage["resources"][number] => {
  const paths = over.paths ?? [edgePath(0, 100)]
  return {
    resource_kind: "route",
    resource_id: "route_1234",
    resource_name: "route_1234",
    machine_id: "",
    machine_name: "",
    upload_bytes: paths.reduce((sum, path) => sum + path.upload_bytes, 0),
    download_bytes: paths.reduce((sum, path) => sum + path.download_bytes, 0),
    paths,
    path_pagination: { limit: 10, offset: 0, total: 1, next_offset: null },
    ...over,
  }
}

test("removed-machine rows show the tunnel name or Removed machine, never Not on a machine or a route id", () => {
  const usage = {
    resources: [
      resource({ resource_kind: "tunnel", resource_id: "tun_1", resource_name: "docs", paths: [edgePath(0, 300)] }),
      resource({ resource_kind: "tunnel", resource_id: "tun_2", resource_name: "api", paths: [edgePath(0, 200)] }),
      resource({
        resource_kind: "route",
        resource_id: "route_aaa",
        resource_name: "route_aaa",
        paths: [edgePath(10, 40)],
      }),
      resource({ resource_kind: "route", resource_id: "route_bbb", resource_name: "", paths: [edgePath(5, 5)] }),
      resource({
        resource_kind: "machine",
        resource_id: "m1",
        resource_name: "hp",
        machine_id: "m1",
        machine_name: "hp",
        paths: [edgePath(500, 0)],
      }),
    ],
  } as unknown as Usage

  const perMachine = usageRows(usage, true, "all", { tunnel: "Tunnel" })
  expect(perMachine.map((row) => [row.key, row.name, row.up + row.down])).toEqual([
    ["m1", "hp", 500],
    ["tunnel:tun_1", "docs", 300],
    ["tunnel:tun_2", "api", 200],
    ["removed", "Removed machine", 60],
  ])

  const perResource = usageRows(
    { resources: [resource({ resource_id: "route_ccc", resource_name: "route_ccc" })] } as unknown as Usage,
    false,
    "all",
    {},
  )
  expect(perResource[0].name).toBe("Removed machine")
})
