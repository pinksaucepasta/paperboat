"use client"

import { ProhibitIcon, SignOutIcon } from "@phosphor-icons/react"
import { AppKindIcon } from "@/components/app-kind-icon"
import { BlockIPDialog } from "@/components/abuse/block-dialogs"
import { ActionDialog } from "@/components/action-dialog"
import { CursorTable } from "@/components/cursor-table"
import { Name, Table } from "@/components/data-table"
import { Panel } from "@/components/page"
import { copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { operatorAction, useApiQuery, type Data, type Schemas } from "@/lib/api"
import { formatPlatform } from "@/lib/format"
import { useCount } from "@/lib/last-count"
import { useCursorList } from "@/lib/paging"

type Session = Schemas["OperatorCustomerSession"]
const kinds: Record<Session["kind"], string> = {
  browser: "Browser",
  app: "App",
  cli: "pb on a computer",
  machine: "A machine’s own sign-in",
}

/** Where a user is signed in, and from which addresses lately. */
export function SignIns({ id, name, version }: { id: string; name: string; version?: number }) {
  const path = `/v1/admin/accounts/${encodeURIComponent(id)}`
  const list = useCursorList<Data<"/v1/admin/accounts/{account_id}/sessions">>(
    `${path}/sessions`,
    {},
    { refetchMs: 60_000 },
  )
  const addresses = useApiQuery<Data<"/v1/admin/accounts/{account_id}/ips">>(["account-ips", id], `${path}/ips`, 60_000)
  const ips = addresses.data?.ips
  const count = useCount("addresses", ips?.length ?? (addresses.isError ? 0 : undefined))
  return (
    <>
      <Panel title="Signed in now">
        <CursorTable
          what="the sign-ins"
          list={list}
          rows={(d) => d.items}
          rowKey={(s) => s.id}
          empty="Not signed in anywhere."
          columns={[
            { header: "Where", cell: (s) => <Name title={s.name || kinds[s.kind]} /> },
            {
              header: "Kind",
              className: "hidden w-56 md:table-cell xl:w-[30%]",
              cell: (s) => (
                <span className="inline-flex items-center gap-1.5">
                  {s.kind === "app" && <AppKindIcon />}
                  {[kinds[s.kind], s.os && formatPlatform(s.os)].filter(Boolean).join(", ")}
                </span>
              ),
            },
            { header: "Last used", className: "w-36 xl:w-[18%]", cell: (s) => <Time iso={s.used_at} relative /> },
            {
              header: "Signed in",
              className: "hidden w-36 sm:table-cell xl:w-[18%]",
              cell: (s) => <Time iso={s.created_at} relative />,
            },
          ]}
          actions={(s) =>
            s.kind === "machine" || version === undefined
              ? []
              : [
                  {
                    key: "end",
                    label: "End sign-in",
                    icon: SignOutIcon,
                    destructive: true,
                    dialog: (c) => (
                      <ActionDialog
                        {...c}
                        title={`End this sign-in of ${name}?`}
                        description={`${s.name || kinds[s.kind]} is signed out now. They can sign in again.`}
                        target={id}
                        destructive
                        reason
                        submitLabel="End sign-in"
                        pendingLabel="Ending sign-in…"
                        run={(h) =>
                          operatorAction("POST", `${path}/sessions/revoke`, h, { revision: version, session_id: s.id })
                        }
                      />
                    ),
                  },
                ]
          }
        />
      </Panel>
      {count > 0 && (
        <Panel title="Recent addresses">
          <Table
            items={ips}
            placeholders={count}
            rowKey={(v) => v.ip}
            empty=""
            columns={[
              {
                header: "Address",
                cell: (v) => <Name title={v.ip} state={v.blocked ? { label: "Blocked", bad: true } : undefined} />,
              },
              {
                header: "Sign-ins",
                className: "hidden w-28 sm:table-cell xl:w-[12%]",
                cell: (v) => (v.blocked ? <span className="text-destructive">Blocked</span> : v.count),
              },
              { header: "Last seen", className: "w-36 xl:w-[15%]", cell: (v) => <Time iso={v.last_seen} relative /> },
            ]}
            actions={(v) => [
              copyAction("address", v.ip),
              ...(v.blocked || v.own
                ? []
                : [
                    {
                      key: "block",
                      label: "Block address",
                      icon: ProhibitIcon,
                      destructive: true,
                      dialog: (c: { open: boolean; onOpenChange: (open: boolean) => void }) => (
                        <BlockIPDialog {...c} address={v.ip} />
                      ),
                    },
                  ]),
            ]}
          />
        </Panel>
      )}
    </>
  )
}
