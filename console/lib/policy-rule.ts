/*
 * A button beside a service, an exit node, a team repository or the empty Recordings page opens Access with a rule for it
 * already written: a link carries the action and what it is for (`/access?allow=team-a:private_access@service:homelab/nas`),
 * and nothing changes until it is saved.
 */

type Allow = "private_access" | "exit_node" | "record" | "config_sync"

/** For `config_sync` the target is a connected team repository's id, so a link can never name a repository of its own. */
export const allowRuleHref = (workspace: string, action: Allow, target: string) =>
  `/access?${new URLSearchParams({ allow: `${workspace}:${action}@${target}` })}` as const

type Repository = { repository_id: string; display_name: string; default_branch: string }

/**
 * The policy file with the link's rule added on top of its list, comments and layout kept: a rule for every member, or
 * the `config_sync` rule giving every machine one of the team's `repositories`. Undefined when the link is not one of
 * ours, is for another workspace, or the file has nowhere to add to.
 */
export function withAllowRule(
  file: string,
  workspace: string,
  allow: string,
  repositories: readonly Repository[] = [],
): string | undefined {
  const link = allow.startsWith(`${workspace}:`) ? allow.slice(workspace.length + 1) : ""
  const repository = repositories.find((item) => link === `config_sync@${item.repository_id}`)
  if (repository)
    return withRule(file, "config_sync", {
      dst: ["machine:*"],
      repository: repository.display_name,
      branch: repository.default_branch,
    })
  const match = /^(private_access|exit_node|record)@((?:service|machine):[^\s"\\]+)$/.exec(link)
  if (!match) return undefined
  return withRule(file, "rules", { src: ["role:member"], dst: [match[2]], allow: [match[1]] })
}

function withRule(file: string, list: "rules" | "config_sync", rule: object) {
  const text = JSON.stringify(rule).replace(/":/g, '": ').replace(/,"/g, ', "')
  const found = new RegExp(`"${list}"\\s*:\\s*\\[`).exec(file)
  if (found) {
    const at = found.index + found[0].length
    const rest = file.slice(at)
    return `${file.slice(0, at)}\n    ${text}${/^\s*\]/.test(rest) ? "\n  " + rest.trimStart() : "," + rest}`
  }
  // A file that has no `config_sync` yet gets one, just above its rules.
  const rules = list === "config_sync" && /"rules"\s*:/.exec(file)
  if (!rules) return undefined
  return `${file.slice(0, rules.index)}"config_sync": [\n    ${text}\n  ],\n  ${file.slice(rules.index)}`
}
