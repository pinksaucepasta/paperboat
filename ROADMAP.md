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

- **Apps:** iPhone and iPad, and a desktop app for macOS, Windows and Linux.
- **Terminals:** typed keys show at once on slow connections, and programs start again after a computer restarts.
- **Files:** links that last longer and work while your computer is off.
- **Access:** access for a limited time that someone asks for and someone approves, checks of a device before it gets in, and
  a lock that lets only your own devices approve a new one.
- **Public links:** PIN, country and firewall rules.
- **Self-hosting:** install through apt, yum and Homebrew, and stable and early release channels.
- **Automation:** a Terraform provider and webhooks.

## Not planned

- **A network adapter (TUN).** Paperboat runs next to your VPN instead of replacing it:
  [why](https://paperboat.cloud/mission/).
- **Recording of SSH sessions.** Terminals opened with Paperboat can be recorded.
