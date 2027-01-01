import { OperatorFromServer } from "@/components/operator-from-server"
import { Shell } from "@/components/shell"
import { readVisitor } from "@/lib/server/operator"

export default async function PanelLayout({ children }: LayoutProps<"/">) {
  return (
    <OperatorFromServer {...await readVisitor()}>
      <Shell>{children}</Shell>
    </OperatorFromServer>
  )
}
