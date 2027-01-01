/**
 * A JSON answer read whole, so a server that restarts mid-answer is the same outage as one that never answers. Anything
 * else streams on as it comes: an export holds up to a million rows, an event stream never ends.
 */
export async function wholeJson(upstream: Response): Promise<Response> {
  const json = /^application\/(problem\+)?json\b/.test(upstream.headers.get("content-type") ?? "")
  return json && upstream.body ? new Response(await upstream.arrayBuffer(), upstream) : upstream
}
