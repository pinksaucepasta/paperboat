"""Paperboat's launchd names on macOS: the one place the smoke, e2e and shell checks take them from.
test_ssh_mac_rows.py compares them with the product's own constants."""
DAEMON = 'paperboatd'
MENU = 'paperboat.menubar'  # the menu bar app's login item, and its bundle identifier
