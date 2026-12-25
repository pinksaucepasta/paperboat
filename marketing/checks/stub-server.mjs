// Stands in for the control plane and the source repository while CI builds and checks the site (tools/ci-job.sh
// marketing_tests): GET /v1/client-configuration, and the two addresses the site asks for a release.
// usage: node checks/stub-server.mjs [port]
import { createServer } from "node:http"

const port = Number(process.argv[2] ?? 18080)
const origin = `http://127.0.0.1:${port}`
const data = {
  issuer: origin,
  installer_base_url: "https://i.test",
  console_url: "https://c.test",
  local_access_base_domain: "l.test",
  ssh_endings: ["s.test", "l.test"],
  preview_base_domain: "p.test",
  tunnel_base_domain: "t.test", // short: the site's terminals refuse a line over 44 characters
  version: "1",
  cli_verification_url: "https://c.test/cli/authorize",
  machines_url: "https://c.test/machines",
  support_email: "support@example.test",
  privacy_url: "https://m.test/legal/privacy/",
}
createServer(({ url }, response) => {
  if (url === "/v1/client-configuration")
    return response.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify({ data }))
  if (url === "/paperboat/releases/latest")
    return response.writeHead(302, { Location: `${origin}/paperboat/releases/tag/test` }).end()
  if (url.endsWith("/app-release.apk"))
    return response.writeHead(302, { Location: `${origin}/paperboat/app-release.apk` }).end()
  response.writeHead(404).end()
}).listen(port, "127.0.0.1")
