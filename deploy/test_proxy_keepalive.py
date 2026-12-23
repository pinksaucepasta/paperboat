"""Every proxy hop drops an idle keep-alive connection before the hop behind it closes it.

When the front of a hop keeps an idle connection longer than the back does, the front can write a request onto a
connection the back has just closed: Cloudflare answers 520, Caddy 502, and a console POST fails for the user
(measured 2026-12-09: console app closes after 5 s, Caddy kept 120 s; Cloudflare reuses 900 s, Caddy kept 300 s;
the server closes after 60 s, the API Caddy kept 120 s).
"""
import pathlib
import re
import unittest

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parent

CLOUDFLARE_ORIGIN_IDLE = 900  # seconds: Cloudflare's Proxy Idle Timeout toward an origin
CONSOLE_APP_IDLE = 5  # seconds: the console/admin Next.js servers' Keep-Alive: timeout=5


def seconds(value):
    total, rest = 0, value
    for amount, unit in re.findall(r"(\d+)([hms])", value):
        total += int(amount) * {"h": 3600, "m": 60, "s": 1}[unit]
        rest = rest.replace(amount + unit, "", 1)
    if rest or not value:
        raise ValueError(value)
    return total


def proxies(caddyfile):
    """[(upstreams, keepalive seconds or None)] for every reverse_proxy block."""
    out = []
    for match in re.finditer(r"reverse_proxy ([^\s{}]+(?: [^\s{}]+)*)( \{)?", caddyfile):
        if not match.group(2):
            out.append((match.group(1), None))
            continue
        depth, end = 1, match.end()
        while depth:
            depth += {"{": 1, "}": -1}.get(caddyfile[end], 0)
            end += 1
        keepalive = re.search(r"\bkeepalive (\S+)", caddyfile[match.end():end])
        out.append((match.group(1), seconds(keepalive.group(1)) if keepalive else None))
    return out


def server_idle_timeout():
    config = (ROOT / "server/internal/config/config.go").read_text()
    return seconds(re.search(r"IdleTimeout:\s+(\d+) \* time\.Second", config).group(1) + "s")


class ProxyKeepAlive(unittest.TestCase):
    def test_api_caddy_drops_idle_server_connections_before_the_server(self):
        # pbh's Caddy in front of the server (helper/internal/containers/server.go reverseProxy, every upstream block).
        idle = server_idle_timeout()
        source = (ROOT / "helper/internal/containers/server.go").read_text()
        keepalives = re.findall(r"keepalive (\d+[hms])", source)
        self.assertEqual(len(keepalives), 1, keepalives)
        self.assertLess(seconds(keepalives[0]), idle, "Caddy's keepalive outlives the server's idle timeout")

    def test_console_host_hops(self):
        caddy = (HERE / "console-host/Caddyfile").read_text()
        apps = proxies(caddy)
        self.assertEqual([u for u, _ in apps], ["172.18.0.1:3102 172.18.0.1:3103", "172.18.0.1:3101"])
        for upstream, keepalive in apps:
            self.assertIsNotNone(keepalive, upstream)
            self.assertLess(keepalive, CONSOLE_APP_IDLE, upstream)
        idle = re.search(r"servers\s*\{\s*timeouts\s*\{\s*idle (\S+)", caddy)
        self.assertIsNotNone(idle, "Caddy's 5 min server idle is shorter than Cloudflare's reuse")
        self.assertGreater(seconds(idle.group(1)), CLOUDFLARE_ORIGIN_IDLE)

    def test_console_host_logs_have_timing_and_no_credentials(self):
        # A stalled page must show at the origin how long the request took (2026-12-17: console sign-in stalled 5-10 min with no
        # origin log), and no log line may hold session cookies, the OAuth code/state, the CLI device code or a one-time id. They
        # also travel nested in return_to, in API paths, in Referer (callback pages set no Referrer-Policy), in Next's router
        # headers and in redirect headers, and Caddy's default log carries the request with every reverse_proxy error.
        # deploy/test_console_caddy.sh proves the same on the adapted config and on real log lines.
        caddy = (HERE / "console-host/Caddyfile").read_text()
        redact = re.search(r"^\(redact\) \{(.*?)^\}$", caddy, re.S | re.M).group(1)
        deleted = set(re.findall(r"^\t(\S+) delete$", redact, re.M))
        self.assertEqual(deleted, {
            "request>headers>Cookie", "request>headers>Authorization", "request>headers>Proxy-Authorization",
            "request>headers>Referer", "request>headers>Next-Url", "request>headers>Next-Router-State-Tree",
            "request>headers>Next-Router-Segment-Prefetch", "resp_headers>Set-Cookie", "resp_headers>Location",
            "resp_headers>X-Action-Redirect", "resp_headers>X-Nextjs-Rewritten-Query"})
        uri = re.findall(r"^\t\tregexp (\S+) (\S+)$", redact, re.M)
        self.assertIn(("([?&](?:code|state|return_to|transaction_id|link))=[^&]*", "$1=REDACTED"), uri)
        for path in ("/api/v1/auth/device/requests/", "/api/v1/github/native-links/"):
            self.assertIn(("^%s[^/?]+" % path, path + "REDACTED"), uri)
        self.assertNotRegex(caddy, r"(?m)^[^#\n]*\blog_credentials", "it would stop the default redaction of credentials")
        # Both loggers filter through the one list: Caddy's default log (global options) and the access log snippet.
        default = re.search(r"^\tlog default \{(.*?)^\t\}$", caddy, re.S | re.M)
        self.assertIsNotNone(default, "Caddy's default log is not filtered")
        snippet = re.search(r"^\(access_log\) \{(.*?)^\}$", caddy, re.S | re.M).group(1)
        for name, block in (("default", default.group(1)), ("access", snippet)):
            self.assertRegex(block, r"format filter \{\s*wrap json\s*fields \{\s*import redact\s*\}\s*\}", name)
            self.assertNotRegex(block, r"\blevel\b", name)
        self.assertIn("output stderr", default.group(1))
        self.assertIn("output stdout", snippet)
        self.assertIn("upstream_latency {http.reverse_proxy.upstream.latency}", snippet)
        # Both sites log only through the filtered snippet: one import each and no log of their own.
        sites = re.findall(r"^\{\$(PAPERBOAT_\w+_HOST)\} \{(.*?)^\}$", caddy, re.S | re.M)
        self.assertEqual([name for name, _ in sites], ["PAPERBOAT_CONSOLE_HOST", "PAPERBOAT_ADMIN_HOST"])
        for name, body in sites:
            self.assertEqual(re.findall(r"^\t(import access_log|log\b.*)$", body, re.M), ["import access_log"], name)
        compose = (HERE / "console-host/compose.yaml").read_text()
        self.assertIn('max-size: "50m", max-file: "4"', compose, "stdout is the container log: its size is capped")

    def test_parser(self):
        self.assertEqual(seconds("16m"), 960)
        self.assertEqual(seconds("1m30s"), 90)
        self.assertEqual(proxies("a { reverse_proxy x:1 }\nb { reverse_proxy y:2 {\n transport http {\n keepalive 4s\n }\n }\n}"),
                         [("x:1", None), ("y:2", 4)])


if __name__ == "__main__":
    unittest.main()
