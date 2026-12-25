/** The yearly choice, saying what it saves once the plan's monthly and yearly prices are known. */
export function YearlyLabel({ off }: { off?: number }) {
  return (
    <>
      Yearly
      {off && <span className="text-success">{off}% off</span>}
    </>
  )
}
