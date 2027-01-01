# Roadmap

What we plan to build, in rough order and without dates. It changes as we learn what people need. What is already there is
in the [changelog](CHANGELOG.md).

Is something missing, or more important to you than its place here says? Open an
[issue](https://github.com/pinksaucepasta/paperboat/issues), or react to the one that exists.

## Next

- **What the alpha turns up.** Fixing what people run into comes before everything below.
- **Nearest region for public tunnels**, so visitors reach a tunnel through the closest one, and more regions.
- **MCP gateway:** publish your own MCP servers through Paperboat, with rules for each tool and person.
- **Screen access:** see and control a computer's screen from the console and the phone.
- **SDK:** use Paperboat inside your own program, in Go first.
- **Exit node for more programs:** git, curl and package installs without setting a proxy.

## Later

- **Apps:** iPhone and iPad, Android on tablets and TV, and a desktop app for macOS, Windows and Linux.
- **Assistant in the console:** ask in your own words, see the change, and it is made only after your yes.
- **Agents:** terminals, commands and ENV for hosted agents too, with one permission for each, off by default.
- **Terminals:** on a slow connection, what you type shows at once instead of after the answer of the machine. Programs start
  again after a computer restarts.
- **Files:** links that last longer and work while your computer is off, and files to a friend's account without a team.
- **ENV:** any vault on any machine.
- **Tunnels:** `pbt`, a small program that only makes tunnels. PIN, country and firewall rules, and more redirect and rewrite
  rules.
- **Connections:** our own connection engine, a switch for "direct or not at all", and a second machine that takes over a shared
  network when the first goes offline.
- **Access:** access for a limited time that someone asks for and someone approves, checks of a device before it gets in, and
  a lock that lets only your own devices approve a new one.
- **Companies:** turn single features off for a whole workspace, and set `pb`'s settings on managed computers.
- **Self-hosting:** install through apt, yum and Homebrew, and stable and early release channels.
- **Automation:** a Terraform provider, and webhooks that call your own address when something happens, such as a machine going
  offline.

## Not planned

- **A network adapter (TUN).** Paperboat runs next to your VPN instead of replacing it:
  [why](https://paperboat.cloud/mission/).
- **Recording of SSH sessions.** Terminals opened with Paperboat can be recorded.
