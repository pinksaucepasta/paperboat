"""macOS over ssh (a macpool runner or a lab Mac with key login). Same POSIX helpers as Linux; the build is pb-darwin-arm64
and pb runs from the per-user privileged helper directory the installer makes."""
from e2e.platforms.linux import LinuxDevice


class MacDevice(LinuxDevice):
    os = 'macos'
    BINARIES = {'Darwin arm64': 'pb-darwin-arm64'}
    PREP = 'export PATH=$HOME/.local/bin:/opt/homebrew/bin:$PATH; '

    def __init__(self, entry, host, log=lambda device, result: None):
        super().__init__(entry, host, log)
        # `pb install` links pb into ~/.local/bin on macOS as well; the lab may name another path.
        self.pb_path = entry.get('pb', '"$HOME/.local/bin/pb"')
