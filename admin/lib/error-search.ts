const hex = "[0-9a-f]"
const reference = new RegExp(`support_${hex}{8}-${hex}{4}-4${hex}{3}-[89ab]${hex}{3}-${hex}{12}`)
const request = /request_[A-Za-z0-9_-]{8,120}/
// A client may name its request itself; the server keeps such an id (diagnostics.NormalizeRequestID) and searches up to 128 characters.
const named = /^(?!support_)[A-Za-z0-9_.:-]{8,128}$/

/** The support reference in what someone pasted, which may be a whole sentence or an error's text. */
export const referenceIn = (text: string) => reference.exec(text)?.[0]
export const requestIn = (text: string) => request.exec(text)?.[0] ?? named.exec(text.trim())?.[0]
