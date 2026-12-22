/** Whether two URLs name the same host and port. The server uses a stored secret only at the host it was saved for. */
export const sameHost = (a: string, b: string) => {
  try {
    return new URL(a).host === new URL(b).host
  } catch {
    return false
  }
}
