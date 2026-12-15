// Browser check for the MCP servers section. Paste into the console of a signed-in tab on /mcp-servers (Personal
// workspace) after publishing a server on a machine with its MCP service up:
//   pb mcp publish test-mcp --port 18089     (any name/port; set window.__mcp / __port)
// Lists the server and compares the page with `GET /v1/mcp-servers`, shows the "New MCP server" command, opens the
// page (status, machine, who can use it, the connect command, the address and what each way is told about
// encryption), switches the allowed tools to a list and back, renames and restores it, and opens the delete
// confirmation without deleting. Checks the server after every step and leaves the server as it found it.
// Prints the steps.
;(async () => {
  const name = window.__mcp ?? "test-mcp"
  const port = window.__port ?? "18089"
  delete window.__mcp
  delete window.__port
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  // Steps so far, readable while a long check runs or if it throws: window.__checkSteps.
  window.__checkSteps = steps
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const until = async (test, ms = 15000) => {
    for (let waited = 0; waited < ms; waited += 250) {
      const found = await test()
      if (found) return found
      await sleep(250)
    }
    return null
  }
  const type = (input, text) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(input, text)
    input.dispatchEvent(new Event("input", { bubbles: true }))
  }
  const main = () => document.querySelector("main main") ?? document.querySelector("main")
  const text = () => main().innerText
  const buttons = (root = main()) => [...root.querySelectorAll("button")]
  const button = (label, root = main()) => buttons(root).find((b) => b.textContent.trim() === label)
  const dialog = () => document.querySelector("[role=dialog], [role=alertdialog]")
  const closeDialog = async () => {
    const d = dialog()
    ;(d && (button("Cancel", d) ?? button("Close", d)))?.click()
    await sleep(500)
  }
  const get = async (path) => {
    for (let attempt = 0; ; attempt++) {
      try {
        return (await (await fetch(`/api/v1/${path}`)).json()).data
      } catch (error) {
        if (attempt >= 4) throw error
        await sleep(600)
      }
    }
  }
  const servers = async () => (await get("mcp-servers?workspace=personal")).items

  // List.
  const known = await servers()
  const mine = known.find((server) => server.name === name)
  pass("MCP server exists on the server", Boolean(mine), name)
  if (!mine) return steps
  const original = mine.allowed_tools
  const row = await until(() => [...main().querySelectorAll("a")].find((a) => a.textContent.trim() === name))
  pass("list shows the server", Boolean(row))
  pass(
    "list rows match the server",
    known.every((server) => text().includes(server.name)),
    `${known.length} MCP servers`,
  )
  const listed = row?.closest("tr")?.innerText ?? ""
  pass(
    "row shows who can use it and its tools",
    /You/.test(listed) && (original === null ? listed.includes("All tools") : /\d+ tools?/.test(listed)),
    listed.replace(/\s+/g, " ").slice(0, 100),
  )

  // New MCP server: the exact command, nothing created.
  button("New MCP server")?.click()
  const create = await until(() => dialog())
  pass(
    "New MCP server shows the pb mcp publish command",
    Boolean(create) && /pb mcp publish \S+ --port \d+/.test(create.innerText),
    create?.innerText.replace(/\s+/g, " ").slice(0, 120) ?? "",
  )
  await closeDialog()
  pass("nothing was created", (await servers()).length === known.length)

  // Page.
  row.click()
  const opened = await until(() => (text().includes("Danger zone") && text().startsWith(name) ? text() : null))
  pass("MCP server page opens", Boolean(opened))
  pass("status is Healthy", Boolean(await until(() => /Healthy/.test(text()), 30000)))
  pass(
    "page links its machine",
    Boolean(
      [...main().querySelectorAll("a")].find((a) => /\/machines\/.+\/mcp-servers/.test(a.getAttribute("href") ?? "")),
    ),
  )
  pass("page shows the pb mcp connect command", text().includes(`pb mcp connect ${name}`))
  pass("page shows the address", text().includes(mine.url))
  // Each way says what it is: the command is end-to-end encrypted, the address is decrypted at the edge.
  const connect = text().slice(text().indexOf("Connect"), text().indexOf("Allowed tools"))
  const [local = "", cloud = ""] = connect.split("Cloud agents")
  pass("local way says end-to-end encrypted", /end-to-end encrypted/i.test(local))
  pass("address never claims end-to-end encryption", cloud.length > 0 && !/end-to-end/i.test(cloud) && /decrypts/.test(cloud))

  // Allowed tools: a list, then all tools again.
  const base = `mcp-servers/${mine.id}`
  const saveTools = async (expected) => {
    const save = button("Save")
    if (!save || save.disabled) return false
    save.click()
    return Boolean(await until(async () => JSON.stringify((await get(base)).allowed_tools) === JSON.stringify(expected)))
  }
  button("Only these tools")?.click()
  await sleep(300)
  pass("an empty list cannot be saved", button("Save")?.disabled === true)
  const add = await until(() => document.querySelector('input[aria-label="Add a tool by name"]'))
  if (add) {
    type(add, "check_tool")
    await sleep(200)
    button("Add")?.click()
    await sleep(300)
    pass("the tool is listed", text().includes("check_tool"))
    pass("only the list is saved", await saveTools(["check_tool"]))
  } else {
    pass("Only these tools opens the editor", false)
  }
  button("All tools")?.click()
  await sleep(300)
  pass("all tools is saved as no list", await saveTools(null))
  if (original !== null) {
    button("Only these tools")?.click()
    const again = await until(() => document.querySelector('input[aria-label="Add a tool by name"]'))
    if (again) {
      type(again, original.join(" "))
      await sleep(200)
      button("Add")?.click()
      await sleep(300)
      pass("original list restored", await saveTools(original))
    }
  }

  // Rename (in place on the title) and restore: the tunnel's rename, so the id stays.
  const rename = async (to) => {
    document.querySelector('button[aria-label="Rename"]')?.click()
    const input = await until(() => document.querySelector('input[aria-label="Name"]'))
    if (!input) return false
    type(input, to)
    await sleep(200)
    input.form.requestSubmit()
    const saved = Boolean(await until(async () => (await get(base)).name === to))
    const settled = await until(
      () => !document.querySelector('input[aria-label="Name"]') && document.querySelector("h1")?.textContent === to,
    )
    return saved && Boolean(settled)
  }
  pass("rename saved on the server", await rename(`${name}-renamed`))
  pass("name restored", await rename(name))

  // Delete asks for the name first; nothing is deleted.
  button("Delete")?.click()
  const confirm = await until(() => document.querySelector("[role=alertdialog]"))
  pass("delete asks to type the name", Boolean(confirm) && confirm.innerText.includes(name))
  pass(
    "delete stays disabled until the name is typed",
    Boolean(confirm) && buttons(confirm).find((b) => b.textContent.trim() === "Delete MCP server")?.disabled === true,
  )
  await closeDialog()
  const last = await get(base)
  pass("MCP server still there at the end", last.desired_state === "active" && last.name === name)
  pass("allowed tools as found", JSON.stringify(last.allowed_tools) === JSON.stringify(original))
  return steps
})()
