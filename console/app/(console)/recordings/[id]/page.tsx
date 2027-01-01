import type { Metadata } from "next"
import { RecordingPlayer } from "@/components/recordings/recording-player"
import { Part } from "@/components/part"

export const metadata: Metadata = { title: "Recording" }

export default function Page({ params }: PageProps<"/recordings/[id]">) {
  return (
    <Part>
      <Player params={params} />
    </Part>
  )
}

async function Player({ params }: Pick<PageProps<"/recordings/[id]">, "params">) {
  const { id } = await params
  return <RecordingPlayer id={id} />
}
