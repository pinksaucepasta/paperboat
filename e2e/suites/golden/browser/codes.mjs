// The hosted sign-up page sometimes says "Invalid one-time code" for the code that was read from the disposable inbox
// (golden G-29 web #1): the code read was not the page's newest. The emailed code is then read again, newest mail first,
// ignoring every code already submitted, and submitted once more, up to EXTRA more times. What a row asserts is untouched.
export const EXTRA = 2
export const INVALID = /invalid one-time code/i

// Submit `code`; while the page rejects it, read the newest unused code and submit that, at most `extra` more times.
// submit(code), rejected() -> whether the page says the code is invalid, readNewest(submittedSet) -> a code or null.
// -> { submitted: [codes in order], rejected: whether the last one was refused too }
export async function submitCodes({ code, submit, rejected, readNewest, extra = EXTRA }) {
  const submitted = []
  let next = code
  for (let attempt = 0; attempt <= extra && next; attempt++) {
    await submit(next)
    submitted.push(next)
    if (!(await rejected())) return { submitted, rejected: false }
    next = attempt < extra ? await readNewest(new Set(submitted)) : null
  }
  return { submitted, rejected: true }
}

// The newest of `messages` ([{ createdAt, code }], code possibly undefined) whose code is not in `submitted`.
export function newestUnused(messages, submitted) {
  const fresh = messages.filter((message) => message.code && !submitted.has(message.code))
  fresh.sort((a, b) => Date.parse(b.createdAt ?? 0) - Date.parse(a.createdAt ?? 0))
  return fresh[0]?.code ?? null
}
