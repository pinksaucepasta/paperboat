"use client"

import { ArrowsClockwiseIcon, PlusIcon, ProhibitIcon, ScrollIcon } from "@phosphor-icons/react"
import { useQuery } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { managesWorkspace, useWorkspace } from "@/lib/api"
import { listPageSize } from "@/lib/offset-page"
import { recipesPageQuery, templates, type Recipe } from "@/lib/recipes"
import { usePageParam } from "@/lib/use-page-param"
import { sections } from "@/lib/sections"
import { ListPager } from "@/components/list-pager"
import { LoadError } from "@/components/load-error"
import { RevokeRecipe, RotateRecipe } from "@/components/recipes/recipe-actions"
import { RowMenus } from "@/components/row-menus"
import { SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { ListOrEmpty } from "@/components/list-or-empty"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Table } from "@/components/data-table"
import { useNow } from "@/lib/use-now"

const base = sections.recipes.href

/** Settings → Recipes: one file turns a computer into a configured machine. */
export function Recipes() {
  const workspace = useWorkspace()
  const now = useNow(60_000)
  const pages = usePageParam(workspace?.id ?? "")
  const list = useQuery(recipesPageQuery(workspace?.id ?? "", pages.page))
  const create = managesWorkspace(workspace) && (
    <Button size="lg" nativeButton={false} render={<Link href={`${base}/new`} />}>
      <PlusIcon data-icon="inline-start" />
      New recipe
    </Button>
  )
  if (list.isError) return <LoadError what="recipes" error={list.error} retry={() => list.refetch()} />
  return (
    <ListOrEmpty isEmpty={list.data && list.data.total === 0} empty={<NoRecipes action={create} />}>
      <section className="flex flex-col gap-3">
        <SectionHeading title="Recipes" action={create} />
        <Table
          items={workspace && list.data?.items}
          rowKey={(recipe) => recipe.id}
          rowProps={(recipe) => ({ "data-recipe": recipe.name })}
          menu={(recipe, draw) =>
            workspace && managesWorkspace(workspace) ? (
              <RecipeMenu workspace={workspace.id} recipe={recipe} row={draw} />
            ) : (
              draw()
            )
          }
          placeholders={3}
          columns={[
            {
              header: "Name",
              bar: "w-28",
              cell: (recipe) => (
                <div className="flex h-[1lh] min-w-0 items-center gap-2">
                  <Link
                    href={`${base}/${encodeURIComponent(recipe.name)}`}
                    className="min-w-0 font-medium after:absolute after:inset-0"
                  >
                    <span className="block truncate-x trim-cap">{recipe.name}</span>
                  </Link>
                  {now > 0 && Date.parse(recipe.expires_at) < now && (
                    <Badge variant="outline" className="font-normal text-muted-foreground trim-cap">
                      Expired
                    </Badge>
                  )}
                </div>
              ),
            },
            {
              header: "Tags",
              className: "hidden w-[20%] md:table-cell",
              bar: "w-20",
              cell: (recipe) => recipe.recipe.tags?.join(", ") || "-",
            },
            {
              header: "Machines",
              className: "w-[24%] sm:w-[18%]",
              cellClassName: "whitespace-nowrap text-foreground tabular-nums",
              bar: "w-12",
              cell: (recipe) => `${recipe.machines}${recipe.max_machines ? ` / ${recipe.max_machines}` : ""}`,
            },
            {
              header: "Expires",
              className: "hidden w-[16%] lg:table-cell",
              cellClassName: "whitespace-nowrap",
              bar: "w-24",
              cell: (recipe) => <Time iso={recipe.expires_at} relative />,
            },
            {
              header: "Last used",
              className: "hidden w-[16%] lg:table-cell",
              cellClassName: "whitespace-nowrap",
              bar: "w-20",
              cell: (recipe) => (recipe.last_used_at ? <Time iso={recipe.last_used_at} relative /> : "Never"),
            },
          ]}
        />
        {list.data && <ListPager page={list.data.page} size={listPageSize} total={list.data.total} go={pages.go} />}
      </section>
    </ListOrEmpty>
  )
}

function RecipeMenu({
  workspace,
  recipe,
  row,
}: {
  workspace: string
  recipe: Recipe
  row: (actions: React.ReactNode) => React.ReactElement
}) {
  const [dialog, setDialog] = useState<"rotate" | "revoke">()
  return (
    <RowMenus
      label={`${recipe.name} actions`}
      entries={[
        { kind: "item", label: "Rotate token", icon: ArrowsClockwiseIcon, onSelect: () => setDialog("rotate") },
        { kind: "item", label: "Revoke", icon: ProhibitIcon, destructive: true, onSelect: () => setDialog("revoke") },
      ]}
      dialogs={
        <>
          {dialog === "rotate" && (
            <RotateRecipe workspace={workspace} recipe={recipe} onClose={() => setDialog(undefined)} />
          )}
          {dialog === "revoke" && (
            <RevokeRecipe
              workspace={workspace}
              recipe={recipe}
              onClose={() => setDialog(undefined)}
              onDone={() => setDialog(undefined)}
            />
          )}
        </>
      }
      row={row}
    />
  )
}

function NoRecipes({ action }: { action: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-6">
      <Empty className="py-12">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <ScrollIcon />
          </EmptyMedia>
          <EmptyTitle>No recipes yet</EmptyTitle>
          <EmptyDescription>A recipe pairs and sets up machines with one command.</EmptyDescription>
        </EmptyHeader>
        <EmptyContent>{action}</EmptyContent>
      </Empty>
      {action && (
        <section className="flex flex-col gap-3">
          <SectionHeading title="Start from" />
          <ul className="grid gap-3 sm:grid-cols-3">
            {templates.map((template) => (
              <li key={template.id}>
                <Link
                  href={`${base}/new?from=${template.id}`}
                  className="flex h-full flex-col gap-0.5 surface rounded-lg p-4 text-sm outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/30"
                >
                  <span className="font-medium">{template.title}</span>
                  <span className="text-muted-foreground">{template.about}</span>
                </Link>
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  )
}
