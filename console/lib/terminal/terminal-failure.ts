/** A failure the terminal page names itself: the code tells the error report that the message is the page's own. */
export const terminalFailure = (code: string, message: string) => Object.assign(new Error(message), { code })
