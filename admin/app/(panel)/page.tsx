import { redirect } from "next/navigation"

/** The panel opens on the Overview. */
export default function Home() {
  redirect("/overview")
}
