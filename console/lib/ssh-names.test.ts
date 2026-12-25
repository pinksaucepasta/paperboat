import { expect, test } from "bun:test"

import { sshName } from "./ssh-names"

test("an ssh command shows the first ending, and only for Paperboat's own names", () => {
  const config = {
    local_access_base_domain: "local.example.test",
    ssh_endings: ["box.test", "exampleboat", "local.example.test"],
  }
  expect(sshName("homelab.local.example.test", config)).toBe("homelab.box.test")
  expect(sshName("192.168.1.50.homelab.local.example.test", config)).toBe("192.168.1.50.homelab.box.test")
  expect(sshName("homelab.example.test", config)).toBe("homelab.example.test")
  expect(sshName("homelab.local.example.test", undefined)).toBe("homelab.local.example.test")
})
