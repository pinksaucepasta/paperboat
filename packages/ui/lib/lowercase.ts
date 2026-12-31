/**
 * For a field whose value the server takes in lowercase only: rewrites what was typed or pasted in the field itself,
 * with the caret kept in place (a new value set by React alone moves it to the end), and answers the value. `clean`
 * may also drop or replace characters.
 */
export function cleanInput(input: HTMLInputElement, clean = (text: string) => text.toLowerCase()): string {
  const typed = input.value
  const value = clean(typed)
  if (value !== typed) {
    const caret = clean(typed.slice(0, input.selectionEnd ?? typed.length)).length
    input.value = value
    input.setSelectionRange(caret, caret)
  }
  return value
}
