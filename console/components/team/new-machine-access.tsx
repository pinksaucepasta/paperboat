import Link from "next/link"
import { useApiQuery, type Workspace } from "@/lib/api"
import { newMachineQuery, newMachineUsers } from "@/lib/policy"
import { Skeleton } from "@/components/ui/skeleton"

/** Who can use a machine added to a team before anyone is given it: whom the team's rules already let, by the server. */
export function NewMachineAccess({ team, current, tone }: { team: Workspace; current?: boolean; tone?: "brand" }) {
  const access = useApiQuery(newMachineQuery(team.id))
  const quiet = tone === "brand" ? "text-white/75" : "text-muted-foreground"
  // The links are only where the sections stand: in this team, for an owner or admin of it.
  const linked = current && (team.role === "owner" || team.role === "admin")
  const to = (href: string, name: string) =>
    linked ? (
      <Link href={href} className="underline underline-offset-4 hover:text-foreground">
        {name}
      </Link>
    ) : (
      name
    )
  const users = access.data && newMachineUsers(access.data, team.name)
  return (
    <p className={`text-xs ${quiet}`} data-new-machine-access={access.isPending ? "loading" : ""}>
      <span className={tone === "brand" ? "font-medium text-white" : "font-medium text-foreground"}>
        Who can use it
      </span>{" "}
      {access.isPending ? (
        <Skeleton className="inline-block h-[0.8em] w-48 align-middle" />
      ) : users ? (
        <>
          {users}, by the team’s {to("/access", "access policy")}.
        </>
      ) : (
        <>
          {/* Without an answer, or for a member who may not read the policy, it does not say "nobody". */}
          {access.data && (access.data.people === undefined ? "Not you yet. " : "Nobody yet. ")}
          An owner or admin of {team.name} gives members access under {to("/team#machine-access", "Machine access")}.
        </>
      )}
    </p>
  )
}
