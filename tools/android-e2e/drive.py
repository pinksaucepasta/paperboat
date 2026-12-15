#!/usr/bin/env python3
"""Drives the Paperboat APK on the emulator against the stack tools/android-e2e/run.sh started: one function per flow.

A flow never skips the next one: every flow runs whatever an earlier one did, and leaves <n>-<name>.png, a log excerpt
(logs/<n>-<name>.log) and a row of flows.md. The exit status is 1 when any flow failed. The UI is read with
`uiautomator dump` (Flutter puts its labels in content-desc) and driven with `input`.

Environment: OUT (output directory), READY (the stack's ready.json; absent when the stack did not come up).
"""
import json
import os
import re
import ssl
import subprocess
import sys
import time
import urllib.error
import urllib.request
import xml.etree.ElementTree as ET
from dataclasses import dataclass

OUT = os.environ["OUT"]
PKG = "cloud.paperboat.app"
try:
    READY = json.load(open(os.environ["READY"]))
except (OSError, ValueError):
    READY = None
LOGCAT = os.path.join(OUT, "logs", "logcat.txt")
FLOWS = []
NAMES = {}  # machine alias -> its DNS name, as the app shows it


class Fail(Exception):
    pass


# ---------------------------------------------------------------- adb and the UI

def adb(*args, timeout=90):
    try:
        return subprocess.run(["adb", *args], capture_output=True, text=True, timeout=timeout).stdout
    except subprocess.TimeoutExpired:
        return ""


def sh(command, timeout=90):
    return adb("shell", command, timeout=timeout)


@dataclass
class Node:
    text: str
    desc: str
    pkg: str
    rid: str
    cls: str
    clickable: bool
    box: tuple

    @property
    def label(self):
        return (self.text + "\n" + self.desc).strip()

    @property
    def center(self):
        return (self.box[0] + self.box[2]) // 2, (self.box[1] + self.box[3]) // 2


def nodes():
    """The screen's accessibility nodes; empty when the app is between two screens for 4 tries."""
    for _ in range(4):
        sh("uiautomator dump /sdcard/ui.xml >/dev/null 2>&1")
        raw = adb("exec-out", "cat", "/sdcard/ui.xml")
        try:
            root = ET.fromstring(raw[raw.index("<hierarchy"):raw.rindex("</hierarchy>") + len("</hierarchy>")])
        except (ValueError, ET.ParseError):
            time.sleep(1)
            continue
        found = []
        for n in root.iter("node"):
            m = re.match(r"\[(\d+),(\d+)\]\[(\d+),(\d+)\]", n.get("bounds", ""))
            if m:
                found.append(Node(n.get("text", ""), n.get("content-desc", ""), n.get("package", ""), n.get("resource-id", ""),
                                  n.get("class", ""), n.get("clickable") == "true", tuple(map(int, m.groups()))))
        return found
    return []


def find(pattern, ns, pkg=None):
    """The first node whose text or description matches (a clickable one wins); lines are anchored with ^ and $."""
    hits = [n for n in ns if re.search(pattern, n.label, re.I | re.M) and (pkg is None or n.pkg == pkg)]
    return next((n for n in hits if n.clickable), hits[0] if hits else None)


def tap(node):
    x, y = node.center
    sh(f"input tap {x} {y}")
    time.sleep(1.2)


def prompts(ns):
    """System dialogs that may appear at any time: a permission prompt (notifications) and an app-not-responding box."""
    for rid in ("permission_allow_button", "permission_allow_foreground_only_button", "aerr_wait"):
        hit = next((n for n in ns if n.rid.endswith(rid)), None)
        if hit:
            tap(hit)
            return True
    return False


def wait_for(pattern, timeout=30, pkg=None):
    end = time.time() + timeout
    while True:
        ns = nodes()
        if prompts(ns):
            continue
        hit = find(pattern, ns, pkg)
        if hit:
            return hit
        if time.time() > end:
            raise Fail(f"not on screen within {timeout} s: /{pattern}/ (saw: {summary(ns)})")
        time.sleep(1.5)


def tap_on(pattern, timeout=30, pkg=None):
    hit = wait_for(pattern, timeout, pkg)
    tap(hit)
    return hit


def summary(ns):
    return " | ".join(dict.fromkeys(n.label.replace("\n", " / ")[:50] for n in ns if n.label))[:300]


def present(pattern, pkg=None):
    return find(pattern, nodes(), pkg) is not None


def scroll_to(pattern, tries=6):
    for _ in range(tries):
        hit = find(pattern, nodes())
        if hit:
            return hit
        sh("input swipe 540 1700 540 700 300")
    raise Fail(f"/{pattern}/ not found while scrolling")


def type_text(text):
    sh("input text '" + text.replace(" ", "%s") + "'")


def back():
    sh("input keyevent 4")
    time.sleep(1)


def start_app():
    sh(f"am start -n {PKG}/.MainActivity")
    time.sleep(2)


def to_machines():
    """The machine list, from wherever the app is."""
    start_app()
    for _ in range(6):
        ns = nodes()
        if find(r"Search machines", ns):
            return
        tab = find(r"^Machines$", ns)
        if tab and tab.box[1] > 1500:
            tap(tab)
        else:
            back()
            start_app()
    raise Fail("could not reach the machine list")


def open_machine(alias):
    to_machines()
    tap_on(rf"^{re.escape(alias)}\b", 30)
    wait_for(r"^Names$|Send files|New terminal", 20)


# ---------------------------------------------------------------- Chrome

def browser():
    installed = sh("pm list packages")
    for pkg in ("com.android.chrome", "com.chrome.beta", "org.chromium.chrome", "com.android.browser"):
        if f"package:{pkg}" in installed:
            return pkg
    raise Fail("no browser on the emulator image")


def open_url(url):
    """Chrome on url from a fresh process (a new trust store, no stale page), past its first-run screens."""
    pkg = browser()
    sh(f"am force-stop {pkg}")
    sh(f"am start -a android.intent.action.VIEW -d '{url}' -p {pkg}")
    time.sleep(3)
    for _ in range(6):
        ns = nodes()
        if prompts(ns):
            continue
        hit = find(r"^(Accept & continue|No thanks|No, thanks|Use without an account|Got it|Not now|Skip|Continue)$", ns, pkg)
        if not hit:
            return
        tap(hit)


def page(pattern, timeout=45):
    """Waits for Chrome to show pattern; a certificate interstitial fails at once."""
    end = time.time() + timeout
    while time.time() < end:
        ns = nodes()
        warn = find(r"Your connection is not private|NET::ERR|ERR_CERT|Not secure", ns)
        hit = find(pattern, ns)
        if hit:
            return hit
        if warn and find(r"Your connection is not private|NET::ERR|ERR_CERT", ns):
            raise Fail(f"Chrome shows a certificate warning: {warn.label[:80]}")
        time.sleep(2)
    raise Fail(f"Chrome did not show /{pattern}/ within {timeout} s (saw: {summary(nodes())})")


# ---------------------------------------------------------------- the stack

def server(method, path, headers=None, body=None):
    context = ssl.create_default_context(cafile=READY["ca"])
    request = urllib.request.Request(f"https://{READY['host']}:{READY['port']}{path}", data=body, method=method, headers=headers or {})
    try:
        with urllib.request.urlopen(request, context=context, timeout=20) as response:
            return response.status, response.read().decode(errors="replace")
    except urllib.error.HTTPError as err:
        return err.code, err.read().decode(errors="replace")


def session_headers():
    return {"Cookie": f"__Host-pb-session={READY['session']}; __Host-pb-csrf={READY['csrf']}", "X-CSRF-Token": READY["csrf"],
            "Origin": f"https://{READY['host']}:{READY['port']}"}


def approve(code):
    status, body = server("POST", f"/v1/auth/device/requests/{code}/approve", session_headers(), b"")
    if status >= 300:
        raise Fail(f"the server refused to approve {code}: {status} {body[:150]}")


def machine(alias, *command, user="pbt"):
    """A command inside a machine's container, as its user."""
    out = subprocess.run(["docker", "exec", "-u", user, "-e", "HOME=/home/pbt", "-e", "XDG_RUNTIME_DIR=/run/user/1000", READY["containers"][alias], *command],
                         capture_output=True, text=True, timeout=60)
    return out.stdout + out.stderr


def ocr(path):
    """Text of a screenshot, plain and inverted (a terminal is light on dark)."""
    text = ""
    negative = path[:-4] + "-negative.png"
    subprocess.run(["convert", path, "-colorspace", "Gray", "-negate", "-resize", "200%", negative], capture_output=True)
    for image in (path, negative):
        try:
            text += subprocess.run(["tesseract", image, "-", "--psm", "6"], capture_output=True, text=True, timeout=60).stdout + "\n"
        except (OSError, subprocess.TimeoutExpired):
            pass
    return text


def shot(name):
    path = os.path.join(OUT, "shots", name)
    with open(path, "wb") as f:
        f.write(subprocess.run(["adb", "exec-out", "screencap", "-p"], capture_output=True).stdout)
    return path


# ---------------------------------------------------------------- flows

def flow(number, name):
    def register(fn):
        FLOWS.append((number, name, fn))
        return fn
    return register


@flow("1", "sign-in")
def sign_in(ev):
    start_app()
    for _ in range(20):
        ns = nodes()
        if prompts(ns):
            continue
        if find(r"Sign in to Paperboat", ns):
            break
        step = find(r"^(Skip|Get started)$", ns)
        if step:
            tap(step)
        time.sleep(1.5)
    else:
        raise Fail("the app showed neither onboarding nor the sign-in screen")
    url = f"https://{READY['host']}:{READY['port']}"
    tap_on(r"^(Use a different server|Change server)$")
    field = None
    for _ in range(10):
        field = next((n for n in nodes() if n.cls == "android.widget.EditText"), None)
        if field:
            break
        time.sleep(1)
    if not field:
        raise Fail("the server dialog has no text field")
    tap(field)
    type_text(url)
    tap_on(r"^Use server$")
    wait_for(rf"Server: {re.escape(url)}", 30)
    ev.append(f"server set to {url}")
    tap_on(r"^Sign in$")
    time.sleep(4)
    start_app()  # the app opens the sign-in page in Chrome; come back to the code
    code = wait_for(r"Sign-in code", 40).desc
    code = re.sub(r"^.*Sign-in code\s*", "", code, flags=re.S).replace(" ", "")
    ev.append(f"code {code}")
    shot("1-sign-in-code.png")
    approve(code)
    ev.append("approved from the script with the seeded session")
    for alias in READY["machines"]:
        row = wait_for(rf"^{re.escape(alias)}\b", 90)
        name = re.search(rf"{re.escape(alias)}\.[a-z0-9.-]+", row.label)
        if name:
            NAMES[alias] = name.group(0)
    ev.append(f"machine list shows {', '.join(READY['machines'])}; names {NAMES}")
    if len(NAMES) < len(READY["machines"]):
        raise Fail(f"the machine rows show no DNS name for every machine: {NAMES}")


def vpn_on():
    start_app()
    tap_on(r"^VPN$")
    if present(r"VPN, on"):
        return
    tap_on(r"VPN, off|VPN, error")
    for _ in range(3):
        ns = nodes()
        if prompts(ns):
            continue
        connect = find(r"^Connect$", ns)
        consent = find(r"^OK$", ns, "com.android.vpndialogs")
        if consent:
            tap(consent)
        elif connect:
            tap(connect)
        elif find(r"VPN, on", ns):
            break
        time.sleep(2)
    wait_for(r"VPN, on", 40)


@flow("2", "vpn-on")
def vpn(ev):
    vpn_on()
    ev.append("app shows VPN, on; tun address: " + (re.search(r"100\.127\.\d+\.\d+", sh("ip -o addr show")) or ["none"])[0])
    if "100.127." not in sh("ip -o addr show"):
        raise Fail("the emulator has no 100.127.x.y interface")


@flow("2b", "vpn-notification")
def vpn_notification(ev):
    try:
        sh("cmd statusbar expand-notifications")
        time.sleep(2)
        notice = None
        for _ in range(5):
            ns = nodes()
            if prompts(ns):
                continue
            notice = find(r"^Disconnect$", ns)
            if notice:
                break
            time.sleep(2)
        shot("2b-vpn-notification-shade.png")
        if not notice:
            raise Fail("no notification: the shade shows no Paperboat notification with a Disconnect action (saw: " + summary(nodes()) + ")")
        ev.append("notification with a Disconnect action is in the shade")
        tap(notice)
        sh("cmd statusbar collapse")
        start_app()
        tap_on(r"^VPN$")
        wait_for(r"VPN, off", 30)
        ev.append("Disconnect turned the VPN off; the app shows VPN, off")
        route = sh("ip route get 100.127.0.1")
        ev.append("route to 100.127.0.1 now: " + route.strip()[:80])
        open_url("http://100.127.0.1")
        time.sleep(15)
        ns = nodes()
        if find(r"e2e-a", ns):
            raise Fail("100.127.0.1 still loads the gateway page with the VPN off")
        ev.append("100.127.0.1 no longer loads")
    finally:
        sh("cmd statusbar collapse")
        try:
            vpn_on()
            ev.append("VPN turned on again for the next flows")
        except Fail as err:
            ev.append(f"could not turn the VPN on again: {err}")


@flow("3", "gateway-page")
def gateway(ev):
    open_url("http://100.127.0.1")
    page(r"e2e-a")
    page(r"e2e-b")
    text = " ".join(n.label for n in nodes())
    ev.append("gateway page lists " + ", ".join(a for a in READY["machines"] if a in text) + "; port 8000 listed: " + str("8000" in text))
    if "8000" not in text:
        raise Fail("the gateway page lists the machines but not port 8000")


def machine_page(scheme, alias):
    if alias not in NAMES:
        raise Fail(f"no DNS name known for {alias} (sign-in did not read it)")
    url = f"{scheme}://8000.{NAMES[alias]}"
    open_url(url)
    page(rf"^{re.escape(alias)}$")
    return url


@flow("4", "machine-ports")
def ports(ev):
    failed = []
    for alias in READY["machines"]:
        try:
            ev.append(f"{machine_page('http', alias)} answered {alias}")
        except Fail as err:
            failed.append(f"{alias}: {err}")
    if failed:
        raise Fail("; ".join(failed))


@flow("5", "ca-and-https")
def ca(ev):
    start_app()
    tap_on(r"^VPN$")
    tap_on(r"^Set up$", 20)
    tap_on(r"^(Save certificate|Save again)$", 20)
    wait_for(r"Save again|Saved", 20)
    saved = sh("ls /sdcard/Download/Paperboat-local-CA.crt 2>&1").strip()
    ev.append("app saved the certificate: " + saved)
    shot("5-ca-saved.png")
    if "No such file" in saved:
        raise Fail("the app's Save certificate wrote no Paperboat-local-CA.crt to Downloads")
    # emulator shortcut: Settings' "Install a certificate" picker is not driven; the file the app saved goes straight
    # into the user credential store, where Android puts a user-installed CA.
    local = os.path.join(OUT, "logs", "paperboat-local-ca.crt")
    adb("pull", "/sdcard/Download/Paperboat-local-CA.crt", local)
    pem = os.path.join(OUT, "logs", "paperboat-local-ca.pem")
    for form in ("PEM", "DER"):
        done = subprocess.run(["openssl", "x509", "-inform", form, "-in", local, "-out", pem], capture_output=True)
        if done.returncode == 0:
            break
    else:
        raise Fail("the saved certificate is not a certificate")
    digest = subprocess.run(["openssl", "x509", "-subject_hash_old", "-noout", "-in", pem], capture_output=True, text=True).stdout.strip()
    adb("push", pem, "/data/local/tmp/local-ca.pem")
    sh(f"mkdir -p /data/misc/user/0/cacerts-added && cp /data/local/tmp/local-ca.pem /data/misc/user/0/cacerts-added/{digest}.0 && "
       f"chown system:system /data/misc/user/0/cacerts-added /data/misc/user/0/cacerts-added/{digest}.0 && "
       f"chmod 644 /data/misc/user/0/cacerts-added/{digest}.0 && restorecon -R /data/misc/user/0/cacerts-added")
    ev.append(f"emulator shortcut: installed as user certificate {digest}.0 with adb (Settings picker not driven)")
    url = machine_page("https", "e2e-a")
    ev.append(f"{url} loaded in Chrome without a warning")


@flow("6", "terminal")
def terminal(ev):
    machine("e2e-a", "rm", "-f", "/tmp/e2e-term.txt")
    open_machine("e2e-a")
    tap_on(r"^New terminal$", 20)
    time.sleep(15)
    shot("6-terminal-opened.png")
    width, height = (int(v) for v in re.search(r"(\d+)x(\d+)", sh("wm size")).groups())
    sh(f"input tap {width // 2} {height // 3}")
    time.sleep(1)
    type_text("echo e2e-$((1234+4321)) | tee /tmp/e2e-term.txt")
    sh("input keyevent 66")
    time.sleep(4)
    path = shot("6-terminal.png")
    seen = ocr(path)
    prompt = re.search(r"pbt@e2e-a|e2e-a:", seen) is not None
    echoed = "e2e-5555" in seen.replace(" ", "")
    arrived = machine("e2e-a", "cat", "/tmp/e2e-term.txt").strip()
    ev.append(f"screen shows a shell prompt: {prompt}; screen shows the output e2e-5555: {echoed}; the file the command wrote on the machine holds: {arrived!r}")
    if arrived != "e2e-5555":
        raise Fail("the command typed in the app's terminal did not run on e2e-a")


@flow("7", "file-send")
def file_send(ev):
    token = f"android-e2e-{int(time.time())}"
    local = os.path.join(OUT, "logs", "e2e-send.txt")
    with open(local, "w") as f:
        f.write(token)
    adb("push", local, "/sdcard/Download/e2e-send.txt")
    sh("am broadcast -a android.intent.action.MEDIA_SCANNER_SCAN_FILE -d file:///sdcard/Download/e2e-send.txt")
    open_machine("e2e-a")
    scroll_to(r"^Send files$")
    tap(find(r"^Send files$", nodes()))
    picked = False
    for _ in range(3):
        ns = nodes()
        hit = find(r"e2e-send\.txt", ns, "com.android.documentsui")
        if hit:
            tap(hit)
            picked = True
            break
        roots = find(r"Show roots|Open drawer|Navigate up", ns, "com.android.documentsui")
        if roots:
            tap(roots)
        downloads = find(r"^Downloads?$", nodes(), "com.android.documentsui")
        if downloads:
            tap(downloads)
        time.sleep(2)
    shot("7-file-picker.png")
    if not picked:
        raise Fail("the file picker did not list e2e-send.txt (saw: " + summary(nodes()) + ")")
    time.sleep(8)
    inbox = machine("e2e-a", "/usr/local/bin/pb", "inbox", "path").strip()
    found = ""
    for _ in range(30):
        found = machine("e2e-a", "grep", "-rlF", token, inbox).strip()
        if found:
            break
        time.sleep(2)
    ev.append(f"app screen: {summary(nodes())[:120]}")
    ev.append(f"machine inbox {inbox} holds the file: {found or 'no'}")
    if not found:
        raise Fail("the file never arrived in e2e-a's inbox")


@flow("8", "machine-details")
def details(ev):
    open_machine("e2e-a")
    sessions = [n.label for n in nodes() if re.search(r"session|terminal", n.label, re.I) and n.clickable]
    text = " ".join(n.label for n in nodes())
    scroll_to(r"^Names$")
    text += " " + " ".join(n.label for n in nodes())
    previews = re.findall(r"[a-z0-9-]+\.public\.example\.test", text)
    ev.append(f"terminal sessions listed: {sessions[:3]}; public names on the screen: {sorted(set(previews))}")
    problems = []
    if not sessions:
        problems.append("no terminal session of flow 6 is listed")
    if len(set(previews)) < 2:
        problems.append("the machine's preview and tunnel are not listed")
    if problems:
        raise Fail("; ".join(problems))


@flow("9", "error-page")
def error_page(ev):
    alias = "e2e-a"
    if alias not in NAMES:
        raise Fail(f"no DNS name known for {alias}")
    open_url(f"http://9999.{NAMES[alias]}")
    hit = page(r"Support reference: support_", 45)
    reference = re.search(r"support_[A-Za-z0-9_-]+", hit.label).group(0)
    ev.append(f"gateway error page shows {reference}")
    status, body = server("GET", f"/v1/support/{reference}", session_headers())
    ev.append(f"GET /v1/support/{reference} with the seeded session: {status} {body[:100]!r}")


# ---------------------------------------------------------------- run

def excerpt(offset, path):
    try:
        with open(LOGCAT, "rb") as f:
            f.seek(offset)
            lines = f.read().decode(errors="replace").splitlines()
    except OSError:
        lines = []
    keep = [ln for ln in lines if re.search(r"GoLog|flutter|AndroidRuntime|paperboat|FATAL|Fatal signal", ln, re.I)]
    with open(path, "w") as f:
        f.write("\n".join(keep[-80:]) + "\n")
    return [ln for ln in keep if re.search(r"FATAL|Fatal signal|AndroidRuntime", ln)][:2]


def main():
    rows = []
    for number, name, fn in FLOWS:
        started = os.path.getsize(LOGCAT) if os.path.exists(LOGCAT) else 0
        ev, status = [], "PASS"
        try:
            if READY is None:
                raise Fail("the stack did not come up: " + open(os.path.join(OUT, "stack", "failed.txt")).read().strip()
                           if os.path.exists(os.path.join(OUT, "stack", "failed.txt")) else "the stack did not come up in time")
            fn(ev)
        except Fail as err:
            status = "FAIL"
            ev.append(str(err))
        except Exception as err:  # a harness bug is a failed flow, never a skipped one
            status = "FAIL"
            ev.append(f"harness error: {err!r}")
        picture = f"{number}-{name}.png"
        shot(picture)
        crashes = excerpt(started, os.path.join(OUT, "logs", f"{number}-{name}.log"))
        if crashes:
            ev.append("logcat: " + " / ".join(c[-110:] for c in crashes))
        print(f"[{status}] {number} {name}: {'; '.join(ev)}", flush=True)
        rows.append((number, name, status, picture, "; ".join(ev)))
    with open(os.path.join(OUT, "flows.md"), "w") as f:
        f.write("| # | flow | result | screenshot | evidence |\n|---|---|---|---|---|\n")
        for number, name, status, picture, evidence in rows:
            f.write(f"| {number} | {name} | {status} | shots/{picture} | {evidence.replace('|', '/')[:600]} |\n")
    with open(os.path.join(OUT, "flows.json"), "w") as f:
        json.dump([dict(zip(("number", "flow", "result", "screenshot", "evidence"), r)) for r in rows], f, indent=1)
    sys.exit(1 if any(r[2] != "PASS" for r in rows) else 0)


if __name__ == "__main__":
    main()
