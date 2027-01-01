"use client"

import { useLastCount } from "@/lib/last-count"
import { TextSkeleton } from "@/components/skeletons"
import { PencilSimpleIcon, PlusIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { managesWorkspace, meQuery, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import {
  PolicyError,
  policyQuery,
  setMachineTags,
  tagNamePattern,
  tagsLive,
  tagsQuery,
  type AccessChange,
} from "@/lib/policy"
import { ChangeList } from "@/components/access/changes-dialog"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Input } from "@/components/input"
import { ErrorMessage } from "@/components/error-reference"
import { Label } from "@/components/label"
import { TextButton } from "@/components/text-button"
import { useShellState } from "@/lib/use-shell-state"
import { FieldError } from "@/components/ui/field"
import { cleanInput } from "@/lib/lowercase"

/** "tag:prod" → "prod": the prefix belongs to the policy file, not to what people read. */
export const tagLabel = (tag: string) => tag.replace(/^tag:/, "")

/** A machine's tags as small chips; each filters the machines list by that tag. */
export function TagChips({ tags, className }: { tags?: string[]; className?: string }) {
  if (!tagsLive || !tags?.length) return null
  return (
    <span className={`inline-flex flex-wrap gap-1 ${className ?? ""}`}>
      {tags.map((tag) => (
        <Badge
          key={tag}
          variant="outline"
          className="font-normal text-muted-foreground"
          render={<Link href={`/?q=${encodeURIComponent(`tag:${tagLabel(tag)}`)}`} />}
        >
          {tagLabel(tag)}
        </Badge>
      ))}
    </span>
  )
}

/** The key of whether a machine's page has no line for its tags. */
export const noTagsLine = "machine-untagged:{machine}"

/** Whether the signed-in person may change this machine's tags (owners/admins any; members their own); undefined while not known. */
function useCanEdit(machine: Machine) {
  const workspace = useWorkspace()
  const tags = useApiQuery(tagsQuery(workspace?.id ?? ""))
  const me = useApiQuery(meQuery).data
  const rights = tags.data?.can_edit
  // Nobody else's without managing the workspace: known before the tags are, so the line does not come and go.
  if (me && !managesWorkspace(workspace) && machine.owner_account !== me.id) return false
  if (tags.isPending || !me) return undefined
  return rights === "all" || (rights === "own_machines" && machine.owner_account === me.id)
}

/** The machine page's tags line, the only place the page shows them: the chips and a small pencil, or "Add tags" when there are none (nothing at all for someone who cannot edit). */
export function MachineTags({ machine }: { machine: Machine }) {
  const [editing, setEditing] = useShellState(`machine-tags.tsx:editing:${machine.id}`, false)
  const canEdit = useCanEdit(machine)
  const has = Boolean(machine.tags?.length)
  const last = useLastCount(noTagsLine, has ? 0 : canEdit === undefined ? undefined : Number(!canEdit))
  if (!tagsLive || (!has && (canEdit === undefined ? last === 1 : !canEdit))) return null
  if (!has && !canEdit) return <TextSkeleton className="w-16" />
  return (
    <span className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground" data-machine-tags>
      <TagChips tags={machine.tags} />
      {canEdit && (
        <TextButton
          aria-label={has ? "Edit tags" : "Add tags"}
          onClick={() => setEditing(true)}
          className="inline-flex items-center gap-1 rounded-sm outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
        >
          {has ? (
            <PencilSimpleIcon className="size-3.5" />
          ) : (
            <>
              <PlusIcon className="size-3.5" />
              Add tags
            </>
          )}
        </TextButton>
      )}
      {editing && <EditTags machine={machine} onClose={() => setEditing(false)} />}
    </span>
  )
}

function EditTags({ machine, onClose }: { machine: Machine; onClose: () => void }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()!
  const all = useApiQuery(tagsQuery(workspace.id))
  const [chosen, setChosen] = useShellState<string[]>(`machine-tags.tsx:chosen:${machine.id}`, machine.tags ?? [])
  const [typed, setTyped] = useShellState(`machine-tags.tsx:typed:${machine.id}`, "")
  const [review, setReview] = useState<{ changes: AccessChange[]; confirm: string } | null>(null)
  const policy = useApiQuery({ ...policyQuery(workspace.id), enabled: Boolean(review) })
  const names = [...new Set([...(all.data?.tags.map((tag) => tag.name) ?? []), ...chosen])].sort()
  const candidate = `tag:${typed.trim().replace(/^tag:/, "")}`
  const typedValid = typed.trim() !== "" && tagNamePattern.test(candidate)
  const save = useMutation({
    mutationFn: (confirm?: string) =>
      setMachineTags(workspace.id, machine.id, chosen, all.data!.policy_version, confirm),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["policy", workspace.id] })
      await queryClient.invalidateQueries({ queryKey: ["machines"] })
      onClose()
    },
    onError: (error) => {
      // Tagging can change who may use the machine: the server lists it first, to confirm.
      if (error instanceof PolicyError && error.status === 412 && error.details.confirm)
        setReview({ changes: error.details.access_changes ?? [], confirm: error.details.confirm })
    },
  })
  const failure = save.error
  const conflict = failure instanceof PolicyError && failure.status === 409
  const toggle = (name: string, on: boolean) => setChosen(on ? [...chosen, name] : chosen.filter((tag) => tag !== name))

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Tags of {machine.alias}</DialogTitle>
        </DialogHeader>
        {review ? (
          <div className="flex flex-col gap-2 text-sm">
            <p>This changes who may use machines:</p>
            <ChangeList changes={review.changes} names={policy.data?.names} />
          </div>
        ) : (
          <>
            <div className="flex max-h-56 flex-col gap-1 overflow-y-auto">
              {names.length === 0 && <p className="text-sm text-muted-foreground">No tags yet. Create one below.</p>}
              {names.map((name) => (
                <Label key={name} className="flex min-h-8 items-center gap-2 text-sm">
                  <Checkbox checked={chosen.includes(name)} onCheckedChange={(on) => toggle(name, Boolean(on))} />
                  {tagLabel(name)}
                </Label>
              ))}
            </div>
            <form
              className="flex gap-2"
              onSubmit={(event) => {
                event.preventDefault()
                if (!typedValid) return
                if (!chosen.includes(candidate)) setChosen([...chosen, candidate])
                setTyped("")
              }}
            >
              <Input
                aria-label="New tag"
                placeholder="New tag, e.g. prod"
                value={typed}
                onChange={(event) => setTyped(cleanInput(event.target))}
                aria-invalid={Boolean(typed.trim()) && !typedValid}
                autoCapitalize="none"
                spellCheck={false}
                autoComplete="off"
              />
              <Button type="submit" variant="outline" disabled={!typedValid}>
                <PlusIcon data-icon="inline-start" />
                Add
              </Button>
            </form>
            {typed.trim() && !typedValid && (
              <FieldError>
                Lowercase letters, digits, dots, dashes and underscores; start with a letter or digit.
              </FieldError>
            )}
          </>
        )}
        {save.isError && !(failure instanceof PolicyError && failure.status === 412) && (
          <p className="text-sm text-destructive">
            {conflict ? (
              "Someone changed the policy meanwhile. Close and open this again to see the current tags."
            ) : (
              <ErrorMessage error={save.error} />
            )}
          </p>
        )}
        <DialogFooter>
          <Button variant="outline" size="lg" onClick={onClose}>
            Cancel
          </Button>
          <Button
            size="lg"
            disabled={save.isPending || !all.data || conflict}
            onClick={() => save.mutate(review?.confirm)}
          >
            {save.isPending ? "Saving…" : review ? "Save and change access" : "Save"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
