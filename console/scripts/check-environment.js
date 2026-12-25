// Browser check for F10-06. Paste into the console of a signed-in tab on /environment (personal
// workspace) after setting `window.__vaultPassword` to the dev account's environment password. Unlocks the
// variables, adds PB_BROWSER_ENV_CHECK with a random value, confirms the name is listed and the value
// and password appear nowhere on the page or in the inputs, then removes it (unless
// `window.__keepVariable` is set, to leave it for a machine to read). Prints the steps.
;(async () => {
  const password = window.__vaultPassword
  delete window.__vaultPassword
  const name = "PB_BROWSER_ENV_CHECK"
  const value = window.__checkValue ?? `check-${crypto.getRandomValues(new Uint32Array(2)).join("")}`
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const until = async (test, ms = 60000) => {
    for (let waited = 0; waited < ms; waited += 200) {
      const found = test()
      if (found) return found
      await sleep(200)
    }
    return null
  }
  const type = (input, text) => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(input), "value").set.call(input, text)
    input.dispatchEvent(new Event("input", { bubbles: true }))
  }
  const button = (label) => [...document.querySelectorAll("button")].find((b) => b.textContent.trim() === label)
  const page = () => document.body.innerText

  const field = await until(() => document.querySelector('input[aria-label="Environment password"]'))
  pass("unlock form shown", Boolean(field))
  type(field, password)
  await sleep(100)
  button("Unlock").click()
  pass("password input cleared on submit", (await until(() => field.value === "" || null, 2000)) !== null)
  const add = await until(() => button("Add variable"))
  pass("unlocked in browser", Boolean(add), add ? "" : (page().match(/That password[^\n]*/) ?? [""])[0])
  if (!add) return steps

  add.click()
  const nameInput = await until(() => document.getElementById("env-name"))
  const valueInput = document.getElementById("env-value")
  type(nameInput, name)
  type(valueInput, value)
  await sleep(100)
  button("Save").click()
  const row = () => document.querySelector(`[data-variable="${name}"]`)
  const listed = await until(row)
  pass("name listed after set", Boolean(listed))
  await until(() => !document.getElementById("env-value") || null)
  const fields = [...document.querySelectorAll("input, textarea")]
  pass(
    "no field holds the value once it is saved",
    !valueInput.isConnected && !fields.some((f) => f.value.includes(value)),
  )
  pass("value never in page text", !page().includes(value))
  pass("password never in page text", !page().includes(password))
  const html = document.documentElement.outerHTML
  pass("value and password never in DOM", !html.includes(value) && !html.includes(password))

  if (window.__keepVariable) return steps
  const menu = row().querySelector('button[aria-label^="Actions for"]')
  for (const type of ["pointerdown", "mousedown", "pointerup", "mouseup", "click"])
    menu.dispatchEvent(new PointerEvent(type, { bubbles: true, cancelable: true, button: 0, pointerType: "mouse" }))
  ;(
    await until(() =>
      [...document.querySelectorAll("[role=menuitem]")].find((item) => item.textContent.trim() === "Remove…"),
    )
  )?.click()
  const confirm = await until(() =>
    [...document.querySelectorAll("[role=alertdialog] button")].find((b) => b.textContent.trim() === "Remove"),
  )
  confirm?.click()
  const gone = await until(() => !row() || null)
  pass("name removed", Boolean(gone))
  return steps
})()
