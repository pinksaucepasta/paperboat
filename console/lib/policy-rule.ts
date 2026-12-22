/*
 * "Allow others" beside a service or an exit node opens Access with a rule for it already written: a link carries the
 * action and what it is for (`/access?allow=team-a:private_access@service:homelab/nas`), and nothing changes until it is saved.
 */

export const allowRuleHref = (workspace: string, action: "private_access" | "exit_node", target: string) =>
  `/access?${new URLSearchParams({ allow: `${workspace}:${action}@${target}` })}` as const

/**
 * The policy file with a rule for every member added on top of its rules, comments and layout kept. Undefined when the
 * link is not one of ours, is for another workspace, or the file has no rules list to add to.
 */
export function withAllowRule(file: string, workspace: string, allow: string): string | undefined {
  const match = /^(private_access|exit_node)@((?:service|machine):[^\s"\\]+)$/.exec(
    allow.startsWith(`${workspace}:`) ? allow.slice(workspace.length + 1) : "",
  )
  const rules = /"rules"\s*:\s*\[/.exec(file)
  if (!match || !rules) return undefined
  const at = rules.index + rules[0].length
  const rule = `{"src": ["role:member"], "dst": [${JSON.stringify(match[2])}], "allow": [${JSON.stringify(match[1])}]}`
  const rest = file.slice(at)
  return `${file.slice(0, at)}\n    ${rule}${/^\s*\]/.test(rest) ? "\n  " + rest.trimStart() : "," + rest}`
}
