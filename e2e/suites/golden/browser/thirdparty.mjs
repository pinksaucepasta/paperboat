// G-28: GitHub answers anonymous page requests from cloud addresses with 429 or 5xx whenever it likes (golden, 2026-12-02:
// 429 on one cell, 503 on the next, one minute apart, no incident). That is its limit, not a broken link: such a link is
// asked again, and when GitHub still refuses it is recorded as unverified. A 404 or any other answer is judged as ever.
export const BACKOFF = [2000, 5000, 10000]
const GITHUB = /(^|\.)github(usercontent)?\.com$/i

export const isGithub = (url) => GITHUB.test(new URL(url).hostname)
export const refused = (status) => status === 429 || (status >= 500 && status < 600)

// get(url) -> { status, text }. Only a GitHub link whose answer is 429 or 5xx is asked again, after each of `backoff`.
export async function getWithRetry(get, url, { sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms)), backoff = BACKOFF } = {}) {
  let answer = await get(url)
  if (!isGithub(url)) return answer
  for (const wait of backoff) {
    if (!refused(answer.status)) break
    await sleep(wait)
    answer = await get(url)
  }
  return answer
}

// How a finished answer for a link that is not ours is recorded: "unverified" (not held against the site), "down" (a third
// party's server failed, which is SETUP-FAIL as before) or "broken".
export function judgeThirdParty(url, status) {
  if (isGithub(url) && refused(status)) return "unverified"
  if ([401, 403, 429, 999].includes(status)) return "unverified"
  if (status >= 500 && status < 600) return "down"
  return "broken"
}
