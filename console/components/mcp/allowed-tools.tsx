"use client"

import { XIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { ApiError } from "@/lib/api"
import { mcpServerKey, patchAllowedTools, type McpServer } from "@/lib/mcp-servers"
import { addTools, sameTools, toolsProblem } from "@/lib/mcp-tools"
import { ErrorMessage } from "@/components/error-reference"
import { Section } from "@/components/section"
import { Button } from "@/components/ui/button"
import { FieldError } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useShellState } from "@/lib/use-shell-state"

/**
 * Which tools agents may call on this server: all of them, or only the names listed. The publishing machine
 * refuses the rest. A save made from an outdated page is refused (412): the page then shows the newer list.
 */
export function AllowedTools({ server }: { server: McpServer }) {
  // A saved or refetched server remounts the editor, so its draft starts from what the server holds.
  return <ToolsEditor key={server.etag} server={server} />
}

function ToolsEditor({ server }: { server: McpServer }) {
  const queryClient = useQueryClient()
  const saved = server.allowed_tools
  const key = `mcp/allowed-tools.tsx:${server.id}`
  const [only, setOnly] = useShellState(`${key}:only`, saved !== null)
  const [names, setNames] = useShellState<string[]>(`${key}:names`, saved ?? [])
  const [typed, setTyped] = useShellState(`${key}:typed`, "")
  const [bad, setBad] = useShellState(`${key}:bad`, "")
  const draft = only ? names : null
  const problem = toolsProblem(draft)
  const dirty = !sameTools(draft, saved)
  const canManage = server.can_manage
  const refresh = () => queryClient.invalidateQueries({ queryKey: mcpServerKey(server.id) })
  const save = useMutation({
    mutationFn: () => patchAllowedTools(server, draft === null ? null : [...draft]),
    onSuccess: async () => {
      await refresh()
      toast.success("Allowed tools saved")
    },
    // Someone else saved first: the refetch remounts the editor with their list, so say so here.
    onError: (error) => {
      if (error instanceof ApiError && error.status === 412) {
        void refresh()
        toast.error("Someone changed this first", { description: "Their list is shown." })
      }
    },
  })
  const add = () => {
    const result = addTools(names, typed)
    if ("bad" in result) return setBad(`“${result.bad.slice(0, 24)}…” is too long. A tool name is up to 128 characters.`)
    setNames(result.list)
    setTyped("")
    setBad("")
  }
  return (
    <Section
      title="Allowed tools"
      action={
        canManage && (
          <Button size="lg" disabled={!dirty || Boolean(problem) || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        )
      }
    >
      <div className="flex flex-col gap-4 pt-3">
        <ToggleGroup
          value={[only ? "only" : "all"]}
          onValueChange={(value) => value[0] && setOnly(value[0] === "only")}
          disabled={!canManage || save.isPending}
          variant="outline"
          spacing={0}
          className="w-full sm:w-80"
        >
          <ToggleGroupItem value="all" className="h-8 flex-1 text-sm">
            All tools
          </ToggleGroupItem>
          <ToggleGroupItem value="only" className="h-8 flex-1 text-sm">
            Only these tools
          </ToggleGroupItem>
        </ToggleGroup>
        {only && (
          <div className="flex min-w-0 flex-col gap-3">
            {canManage && (
              <form
                className="flex gap-2"
                onSubmit={(event) => {
                  event.preventDefault()
                  add()
                }}
              >
                <Input
                  aria-label="Add a tool by name"
                  placeholder="Add a tool by name"
                  value={typed}
                  onChange={(event) => setTyped(event.target.value)}
                  disabled={save.isPending}
                  autoComplete="off"
                  spellCheck={false}
                  className="font-mono"
                />
                <Button type="submit" variant="outline" size="lg" disabled={!typed.trim() || save.isPending}>
                  Add
                </Button>
              </form>
            )}
            {bad && <FieldError>{bad}</FieldError>}
            {names.length > 0 && (
              <ul className="-mx-2 flex max-h-56 flex-col overflow-y-auto">
                {names.map((name) => (
                  <li key={name} className="flex h-10 min-w-0 items-center gap-3 rounded-md px-2 text-sm">
                    <span className="min-w-0 flex-1 truncate font-mono text-code">{name}</span>
                    {canManage && (
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        aria-label={`Remove ${name}`}
                        className="text-muted-foreground"
                        disabled={save.isPending}
                        onClick={() => setNames(names.filter((other) => other !== name))}
                      >
                        <XIcon />
                      </Button>
                    )}
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}
        <p className="text-xs text-muted-foreground">
          {only ? "Agents can call only these tools. Other calls are refused." : "Agents can call every tool."}
        </p>
        {problem && dirty && <FieldError>{problem}</FieldError>}
        {save.isError && !(save.error instanceof ApiError && save.error.status === 412) && (
          <FieldError>
            <ErrorMessage error={save.error} />
          </FieldError>
        )}
      </div>
    </Section>
  )
}
