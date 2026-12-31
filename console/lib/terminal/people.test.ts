import { expect, test } from "bun:test"
import type { HostParticipant, TerminalSession } from "@/lib/terminal/use-terminal-connection"
import { peopleIn } from "@/components/terminal/terminal-people"

test("somebody with a window that can type is shown as able to type, whichever window comes first", () => {
  const window = (attachment_id: string, role: HostParticipant["role"]) =>
    ({
      attachment_id,
      account_id: "usr_1",
      client_id: "c",
      role,
      connected_at: "2026-01-01T00:00:00Z",
    }) as HostParticipant
  const watching = window("at_1", "viewer")
  const typing = window("at_2", "interactive")
  for (const attached of [
    [watching, typing],
    [typing, watching],
  ]) {
    const people = peopleIn(attached, {} as TerminalSession)
    expect(people).toHaveLength(1)
    expect(people[0]).toMatchObject({ role: "interactive", windows: 2 })
  }
})
