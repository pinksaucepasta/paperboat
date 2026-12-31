"use client"

import { useCount } from "@/lib/last-count"
import { HoverTip } from "@/components/hover-tip"
import { useQuery } from "@tanstack/react-query"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { managesWorkspace, meQuery, useApiQuery, useWorkspace } from "@/lib/api"
import { madeBy } from "@/lib/policy"
import { failedSections, recipeQuery, type RecipeMachine } from "@/lib/recipes"
import { sections } from "@/lib/sections"
import { LoadError } from "@/components/load-error"
import { StatusDot, WithDot } from "@/components/status-dot"
import { RevokeRecipe, RotateRecipe } from "@/components/recipes/recipe-actions"
import { DangerRow, DangerZone, Row, Section, SectionHeading } from "@/components/section"
import { ListSkeleton, TextSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { useRemember } from "@/lib/recents"
import { useShellState } from "@/lib/use-shell-state"

const base = sections.recipes.href

/** One recipe: its file, how it stands, its machines; rotate and revoke with the same impact text as the CLI. */
export function RecipePage({ name }: { name: string }) {
  const workspace = useWorkspace()
  const me = useApiQuery(meQuery).data
  const router = useRouter()
  const [dialog, setDialog] = useShellState<"rotate" | "revoke">("recipes/recipe-page.tsx:dialog")
  const query = useQuery(recipeQuery(workspace?.id ?? "", name))
  useRemember(query.data && { type: "recipe", id: name, name, href: `${base}/${encodeURIComponent(name)}` })
  useCount("lines", query.data?.recipe.source.trimEnd().split("\n").length)
  useCount("machines", query.data?.machines.length)
  if (query.isError) return <LoadError what={name} error={query.error} retry={() => query.refetch()} />
  if (!query.data || !workspace) return <LoadingRecipe />
  const { recipe, machines } = query.data
  const manage = managesWorkspace(workspace)
  const limit = recipe.max_machines ? ` of ${recipe.max_machines}` : ""
  return (
    <div className="flex flex-col gap-8">
      <Section
        title="Recipe"
        action={
          manage && (
            <div className="flex gap-2">
              <DangerButton onClick={() => setDialog("rotate")}>Rotate token</DangerButton>
              <Button
                size="lg"
                nativeButton={false}
                render={<Link href={`${base}/${encodeURIComponent(recipe.name)}/edit`} />}
              >
                Edit
              </Button>
            </div>
          )
        }
      >
        <Row label="Revision">{recipe.revision}</Row>
        <Row label="Token">
          <span className="font-mono text-xs">{recipe.token}</span>
        </Row>
        <Row label="Expires">
          <Time iso={recipe.expires_at} relative />
        </Row>
        {workspace?.kind === "team" && (
          <Row label="Created by">{madeBy(recipe.created_by, recipe.created_by_name, me?.email)}</Row>
        )}
      </Section>
      <section className="flex flex-col gap-3">
        <SectionHeading title="File" />
        <pre data-recipe-file className="overflow-x-auto surface rounded-lg p-4 font-mono text-xs leading-relaxed">
          {recipe.source}
        </pre>
      </section>
      <section className="flex flex-col gap-3">
        <SectionHeading title={`Machines · ${recipe.machines}${limit}`} />
        {machines.length === 0 ? (
          <p className="border-t border-divider py-6 text-sm text-muted-foreground">No machines yet.</p>
        ) : (
          <ul className="flex flex-col border-t border-divider">
            {machines.map((machine) => (
              <MachineLine key={machine.id} machine={machine} revision={recipe.revision} />
            ))}
          </ul>
        )}
      </section>
      {manage && (
        <DangerZone>
          <DangerRow
            title="Revoke this recipe"
            description="Its token stops working and its machines are removed."
            action="Revoke"
            onAction={() => setDialog("revoke")}
          />
        </DangerZone>
      )}
      {dialog === "rotate" && (
        <RotateRecipe workspace={workspace.id} recipe={recipe} onClose={() => setDialog(undefined)} />
      )}
      {dialog === "revoke" && (
        <RevokeRecipe
          workspace={workspace.id}
          recipe={recipe}
          onClose={() => setDialog(undefined)}
          onDone={() => router.push(base)}
        />
      )}
    </div>
  )
}

/** The page's own headings, buttons and labels, with its file and machines as long as they were the last time. */
function LoadingRecipe() {
  const workspace = useWorkspace()
  const lines = useCount("lines", undefined, 8)
  const machines = useCount("machines", undefined, 1)
  const manage = managesWorkspace(workspace)
  const labels = ["Revision", "Token", "Expires", ...(workspace?.kind === "team" ? ["Created by"] : [])]
  return (
    <div inert className="flex flex-col gap-8">
      <Section
        title="Recipe"
        action={
          manage && (
            <div className="flex gap-2">
              <DangerButton>Rotate token</DangerButton>
              <Button size="lg">Edit</Button>
            </div>
          )
        }
      >
        {labels.map((label) => (
          <Row key={label} label={label}>
            <TextSkeleton className="w-24" />
          </Row>
        ))}
      </Section>
      <section className="flex flex-col gap-3">
        <SectionHeading title="File" />
        <div className="surface rounded-lg p-4 font-mono">
          {Array.from({ length: Math.min(lines, 60) }, (_, index) => (
            <TextSkeleton key={index} line="text-xs leading-relaxed" className={index % 3 ? "w-64" : "w-40"} />
          ))}
        </div>
      </section>
      <section className="flex flex-col gap-3">
        <SectionHeading title="Machines" />
        {machines ? (
          <ListSkeleton rows={machines} detail="w-32" />
        ) : (
          <div className="border-t border-divider py-6">
            <TextSkeleton className="w-32" />
          </div>
        )}
      </section>
    </div>
  )
}

function MachineLine({ machine, revision }: { machine: RecipeMachine; revision: number }) {
  const failed = failedSections(machine)
  return (
    <li
      className="flex min-h-14 flex-wrap items-center gap-3 border-b border-divider py-2 text-sm"
      data-machine={machine.name}
    >
      <span className="min-w-0 flex-1">
        <WithDot
          dot={
            <HoverTip label={machine.online ? "Online" : "Offline"} content={<StatusDot online={machine.online} />} />
          }
        >
          <Link href={`/machines/${machine.id}`} className="font-medium hover:underline">
            {machine.name}
          </Link>
        </WithDot>
        <span className="block truncate text-muted-foreground">
          {machine.applied_revision === 0
            ? "Not applied yet"
            : machine.applied_revision === revision
              ? `Applied revision ${revision}`
              : `Applied revision ${machine.applied_revision}, now ${revision}`}
          {failed.length > 0 && <span className="text-destructive"> · {failed.join("; ")}</span>}
        </span>
      </span>
      <span className="text-muted-foreground">
        {machine.remove_at ? (
          <>
            removed <Time iso={machine.remove_at} relative />
          </>
        ) : (
          !machine.online &&
          machine.last_seen_at && (
            <>
              seen <Time iso={machine.last_seen_at} relative />
            </>
          )
        )}
      </span>
    </li>
  )
}
