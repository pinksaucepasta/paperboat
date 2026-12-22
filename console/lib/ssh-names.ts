import type { components } from "@/lib/api-schema"

type SshNames = Pick<components["schemas"]["ClientConfiguration"], "local_access_base_domain" | "ssh_endings">

/**
 * The name to show in an ssh command for a machine or service address (`nas.homelab.<local access domain>`): the same name
 * under the ending the server lists first. Only for ssh; browser links keep the address they have.
 */
export function sshName(host: string, config: SshNames | undefined): string {
  const ending = `.${config?.local_access_base_domain}`
  const shown = config?.ssh_endings[0]
  return shown && host.endsWith(ending) ? `${host.slice(0, -ending.length)}.${shown}` : host
}
