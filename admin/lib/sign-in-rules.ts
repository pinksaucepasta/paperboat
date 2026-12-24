/** What a list field holds: one entry per line or comma, without blanks or repeats. The server checks each one. */
export const entries = (text: string) => [
  ...new Set(
    text
      .split(/[\n,]/)
      .map((line) => line.trim())
      .filter(Boolean),
  ),
]
