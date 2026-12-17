import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { ApiError } from "@/lib/api"
import { ErrorMessage } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import RouteError from "@/app/error"
import { checked } from "@/lib/api"

const reference = "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64"

test("every error state shows its reference with a copy button: a form error, a failed load, a refusal", () => {
  const server = new ApiError(503, "unavailable", "Paperboat is temporarily unavailable.", undefined, undefined, {
    reference,
  })
  const form = renderToStaticMarkup(<ErrorMessage error={server} />)
  expect(form).toContain("Paperboat is temporarily unavailable.")
  expect(form).toContain(`Reference:`)
  expect(form).toContain(reference)
  expect(form).toContain('aria-label="Copy reference"')

  const load = renderToStaticMarkup(<LoadError what="machines" error={server} retry={() => {}} />)
  expect(load).toContain("Couldn’t load machines.")
  expect(load).toContain(reference)

  const refusal = renderToStaticMarkup(
    <LoadError
      what="usage"
      error={new ApiError(403, "team_sso_required", "Use SSO.", undefined, undefined, { reference })}
      retry={() => {}}
    />,
  )
  expect(refusal).toContain("Use SSO.")
  expect(refusal).toContain(reference)

  // No server answered: a support reference of the console's own stands in, in the same place.
  const offline = renderToStaticMarkup(<ErrorMessage error={new ApiError(0, "network", "Couldn’t reach Paperboat.")} />)
  expect(offline).toMatch(/Reference:.*support_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/)
})

test("an error only the browser made shows no reference: nothing on the server or in the tracker would answer to it", () => {
  const made = [
    new ApiError(403, "team_entitlement_required", "An active Team plan is needed."),
    new ApiError(409, "recording_key_conflict", "Reload and try again."),
    new ApiError(0, "bucket_unreachable", "The browser could not read the team bucket."),
    new ApiError(409, "machine_limit_reached", "This workspace has reached its machine limit."),
  ]
  for (const error of made) {
    const html = renderToStaticMarkup(<ErrorMessage error={error} />)
    expect(html).toContain(error.message)
    expect(html).not.toContain("Reference:")
  }
  // The same refusal with the server's own reference still shows it, and an unexpected failure still gets one.
  expect(renderToStaticMarkup(<ErrorMessage error={new ApiError(409, "x", "No.", undefined, undefined, { reference })} />)).toContain(reference)
  expect(renderToStaticMarkup(<ErrorMessage error={new Error("render")} />)).toContain("Reference:")
})

test("no text promises a reference the page does not show", () => {
  // A crash the browser made (a thrown ApiError 4xx / status 0) shows no reference, so the sentence does not point at one.
  const made = renderToStaticMarkup(<RouteError error={new ApiError(0, "bucket_unreachable", "x")} retry={() => {}} />)
  expect(made).not.toContain("reference below")
  expect(made).not.toContain("Reference:")
  const bug = renderToStaticMarkup(<RouteError error={new Error("render")} retry={() => {}} />)
  expect(bug).toContain("send us the reference below")
  expect(bug).toContain("Reference:")
  // An answer that cannot be read, with no Support-Reference header, is a 502 the console does not report: no reference to point at.
  const unreadable = (() => {
    try {
      return checked("GET", "me", { id: 1 })
    } catch (error) {
      return error as ApiError
    }
  })() as ApiError
  expect(unreadable.code).toBe("invalid_response")
  expect(unreadable.message).not.toMatch(/reference/i)
  expect(renderToStaticMarkup(<ErrorMessage error={unreadable} />)).not.toContain("Reference:")
})
