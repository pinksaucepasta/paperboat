"use client"

import { useState } from "react"
import { BlockDialog } from "@/components/abuse/block-dialogs"
import { ActionDialog } from "@/components/action-dialog"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/dialog"
import { Facts } from "@/components/page"
import { Owner, personName } from "@/components/links"
import { ListToolbar } from "@/components/list-toolbar"
import { copyAction, type RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { operatorAction, useCan, type Data, type Schemas } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

type Block = Schemas["OperatorBlock"]

const reasonOf = (b: Block) => (b.legal ? `${b.reason} (asked for by a court or authority)` : b.reason)
const ownerOf = (b: Block, people: boolean, withEmail?: boolean) =>
  b.kind === "ip" ? (
    "Anyone using it"
  ) : b.owner ? (
    people ? (
      <Owner person={b.owner} withEmail={withEmail} />
    ) : (
      personName(b.owner)
    )
  ) : (
    "Nobody"
  )
const untilOf = (b: Block) => (b.expires_at ? <Time iso={b.expires_at} relative /> : b.running ? "No end" : "Ended")

function unblock(b: Block): RowAction {
  return {
    key: "unblock",
    label: "Unblock",
    dialog: (c) =>
      b.kind === "ip" ? (
        <ActionDialog
          {...c}
          title={`Unblock ${b.value}?`}
          description="People can sign up and sign in from it again."
          target={b.id}
          submitLabel="Unblock"
          pendingLabel="Unblocking…"
          run={(h) => operatorAction("POST", `/v1/admin/ip-blocks/${encodeURIComponent(b.id)}/remove`, h, {})}
        />
      ) : (
        <ActionDialog
          {...c}
          title={`Unblock ${b.value}?`}
          description="Visitors reach the app again."
          target={b.value}
          submitLabel="Unblock"
          pendingLabel="Unblocking…"
          run={(h) =>
            operatorAction("POST", `/v1/admin/publications/${encodeURIComponent(b.value)}/unblock`, h, {
              revision: b.revision,
            })
          }
        />
      ),
  }
}

/** Blocked addresses of tunnels and blocked IPs, in one list. */
export function Blocked() {
  const admin = useCan("admin")
  const people = useCan("people")
  const [typed, setTyped, q] = useUrlSearch("q")
  const [state, setState] = useUrlParam("state")
  const [adding, setAdding] = useState(false)
  const [open, setOpen] = useState<Block>()
  const list = useCursorList<Data<"/v1/admin/blocks">>("/v1/admin/blocks", { q, state }, { refetchMs: 60_000 })
  return (
    <div className="flex flex-col gap-3">
      <ListToolbar
        search={{ value: typed, onChange: setTyped, placeholder: "Search by address or IP" }}
        filters={[
          {
            key: "state",
            label: "State",
            value: state || undefined,
            onChange: (v) => setState(v ?? ""),
            options: { ended: "No longer blocked" },
          },
        ]}
      >
        <Button size="lg" onClick={() => setAdding(true)}>
          Block
        </Button>
      </ListToolbar>
      <CursorTable
        what="what is blocked"
        list={list}
        rows={(d) => d.blocks}
        rowKey={(b) => `${b.kind}:${b.id}`}
        empty={q ? "Nothing blocked matches." : state ? "Nothing was unblocked yet." : "Nothing is blocked."}
        actions={(b) => [
          copyAction(b.kind === "ip" ? "IP" : "address", b.value),
          ...(b.running && (b.kind === "address" || admin) ? [unblock(b)] : []),
        ]}
        columns={[
          { header: "Blocked", cell: (b) => <Name title={b.value} onOpen={() => setOpen(b)} /> },
          { header: "Reason", className: "hidden w-1/5 sm:table-cell xl:w-[17%]", cell: reasonOf },
          { header: "Owner", className: "hidden w-36 lg:table-cell xl:w-[14%]", cell: (b) => ownerOf(b, people) },
          { header: "By", className: "hidden w-36 xl:table-cell xl:w-[14%]", cell: (b) => b.blocked_by || "Paperboat" },
          { header: "Until", className: "hidden w-32 sm:table-cell xl:w-[13%]", cell: untilOf },
          { header: "Since", className: "w-32 xl:w-[13%]", cell: (b) => <Time iso={b.created_at} relative /> },
        ]}
      />
      {open && (
        <Dialog open onOpenChange={(shown) => !shown && setOpen(undefined)}>
          <DialogContent className="max-h-[90svh] gap-4 overflow-y-auto sm:max-w-lg">
            <DialogHeader>
              <DialogTitle>{open.value}</DialogTitle>
            </DialogHeader>
            <Facts
              single
              rows={[
                ["Reason", reasonOf(open)],
                ["Owner", ownerOf(open, people, true)],
                ["By", open.blocked_by || "Paperboat"],
                ["Since", <Time key="s" iso={open.created_at} />],
                ["Until", untilOf(open)],
              ]}
            />
          </DialogContent>
        </Dialog>
      )}
      {adding && <BlockDialog admin={admin} open onOpenChange={setAdding} />}
    </div>
  )
}
