#!/usr/bin/env python3
"""Write shared/redact/errorwords.txt: the words an error text may keep when it leaves a machine (redact.ErrorText).

The list is the wording of the programs' own error strings (the literals of errors.New, Errorf and error constructors
in non-test Go files) and log messages, their snake_case literals (error codes and the like) and package names, plus the fixed wording of the Go runtime, standard library and network dependencies below. A word
that is not listed is redacted, so a missing word costs detail, never privacy. Never add a word that could name a
person, an organisation, a machine or a customer's resource.

Run from the repository root after adding error strings worth reading in reports, and review the diff.
With --check it only compares the two files with what it would write and fails when they differ
(shared/redact/errorwords_test.go runs that check).
"""
import re
import subprocess
import sys

# Fixed wording of errno, io, context, net, TLS, x509, DNS, HTTP, JSON, SQL, QUIC, multiplexer and process errors.
LIBRARY = """
a accept accepted access address after alert already an and any application are argument at authentication authority
available await awaiting bad basic be bearer because been before begin bind binding blocked body broken buffer busy but by bytes
call can cancel canceled cancelled cannot certificate chain channel check child cipher cleanup client close closed
closing code commit committed compatible complete completed concurrent condition configuration conflict conn connect
connected connection connectex constraint content context continue control copy corrupt count create created
credential crypto data database datagram dead deadline decode decoding default defined delete denied descriptor
destination detected deadlock device dial did directory disabled disconnected disk does domain done down downgrade
duplicate during each empty encode encoding end endpoint entity entry eof error escape established exceeded exchange
exec executable exist exists exit exited expected expired expiry extension fail failed failure fatal fetch field file
files find finished first flag flight flow for forbidden format found frame from full function gateway get getting
given goaway going gone group handler handshake has have header headers host hostname hung i idle if illegal in
incompatible incomplete inconsistent incorrect index inet initial input insecure insufficient integer integrity
interface internal interrupted into invalid io is issued it key keepalive kill killed large last length level
lifetime limit line link listen listener load local lock locked long lookup lost malformed many map match maximum may
memory message method mismatch missing mode module more msg multiple must mux name need needed negative negotiate
network new next nil no non none not nothing now null number object of off offset old on once one only open opened
operation or order other out outside over overflow owner packet panic parameter parent parse parsing part party path
payload peer pending permission permitted pipe placed please point policy pool port premature present previous
primary private privileges process program protocol provided proxy public query queue quic quota range rate read
reading reason receive received record recv redirect redirects refused rejected relation release remaining remote
removed replaced reply request required reset resolve resolver resource response result retry return returned reused
revoked rolled root round route row rows run running safe scan scheme second security see seek segment select send
sending sent sequence serialize server service session set settings shorter shut shutdown signal signed size skipped
socket software some source space specified stage stale start started starting state statement status still stop
stopped storage stream streams string structure subject success such sum supplied support supported switch symbolic
sync syntax system table tag target tcp temporary terminated terminating test than that the their them then there
they this through time timed timeout timer timestamp tls to token too total transaction transfer transport trip
true truncated trust trusted try tunnel type udp unable unauthorized unavailable unexpected unix unknown unmarshal
unreachable unrecognized unsupported until up update upgrade upstream usage use used user using value version via
violates violation wait waiting want was way when where which while wildcard will window with within without work
worker would write writing wrong yet you your zero
x509 sqlstate http https h2 h2c h3 ipv4 ipv6 tcp4 tcp6 udp4 udp6 dns doh dot ssh sftp grpc websocket wss ws derp stun
turn ocsp crl san sni alpn mtu nat acme jwt jwks oauth oidc pem der rsa ecdsa ed25519 sha256 hmac aes gcm chacha20
poly1305 tls1 utf8 json yaml toml sql postgres pgx smtp ntp wsarecv wsasend getaddrinfow getaddrinfo readfrom writeto
sendto recvfrom setsockopt getsockopt fork flock fsync rename unlink mkdir rmdir stat lstat chmod chown openat
syscall errno stdin stdout stderr systemd launchd docker container image
nginx cloudflare caddy envoy
"""
# Standard library and dependency packages whose names show up in errors (shared/redact/gopackages.txt).
LIBRARY_PACKAGES = """
bufio bytes context crypto/tls crypto/x509 database/sql encoding/json errors fmt io io/fs log/slog main mime
mime/multipart net net/http net/http/httputil net/netip net/url os os/exec os/signal os/user path/filepath runtime
strconv strings sync sync/atomic syscall testing time
"""
MODULES = ["shared", "server", "edge", "relay", "helper", "cli"]
# A snake_case string literal in the programs' code: their error codes, causes, stages and field names.
CODE = re.compile(r"\"([a-z][a-z0-9]*(?:_[a-z0-9]+)+)\"")
# A fixed word list kept as one raw string: set(`word word`).
CODES = re.compile(r"\bset\(`([^`]*)`\)")
EXTRA = {"i/o", "http/1.0", "http/1.1", "http/2", "http/2.0", "http/3", "and/or", "read/write", "tls/ssl",
         "can't", "couldn't", "doesn't", "don't", "isn't", "wasn't", "won't", "aren't", "didn't", "hasn't"}
# Names that appear as examples in the programs' error strings, and everyday words that are the placeholder for
# user-supplied text ("private close detail"): never listed, even if a real error literal uses one later.
DENY = {"zoe", "zoe-build", "detail", "details"}
# Go source tokens that hold no error wording or that must be skipped whole: comments are prose (a comment quoting
# fmt.Errorf("%w: detail") is not an error string), so they are blanked before the literals are read.
TOKEN = re.compile(r"\"(?:[^\"\\\n]|\\.)*\"|`[^`]*`|'(?:[^'\\\n]|\\.)+'|(//[^\n]*|/\*.*?\*/)", re.S)

CONSTRUCTORS = r"(?:errors\.New|[A-Za-z]*Errorf|[A-Za-z]*[Ee]rror(?:String)?|commandError|safeJobMonitorFailure|usageError)\(\s*"
LITERAL = r"(\"(?:[^\"\\\n]|\\.)*\"|`[^`]*`)"
# The fixed message of a log line: log.Warn("text"), log.InfoContext(ctx, "text").
MESSAGE = re.compile(r"\.(?:Debug|Info|Warn|Error)(?:Context\(\s*[^,\"\n]+,|\()\s*" + LITERAL)
WORD = re.compile(r"[A-Za-z]+(?:[-_][A-Za-z0-9]+)*")


def without_comments(source):
    return TOKEN.sub(lambda m: " " if m.group(1) is not None else m.group(0), source)


def words_of(text):
    text = re.sub(r"\\.", " ", text)
    text = re.sub(r"%[-+# 0-9.*\[\]]*[a-zA-Z]", " ", text)
    # Quoted parts of an error literal are examples or names, and ErrorText removes quoted text anyway.
    text = re.sub(r"'[^']*'|\"[^\"]*\"", " ", text)
    for token in text.split():
        token = token.strip(".,:;!?()[]{}<>")
        if "." in token or "/" in token or "@" in token:
            continue
        for match in WORD.finditer(token):
            word = match.group(0).lower()
            if len(word) > 1 and len(word) <= 32 and not re.search(r"\d", word):
                yield word


def generate():
    """The text of each generated file, keyed by its path, computed in memory."""
    files = subprocess.run(["git", "ls-files", "-z", "--", *MODULES],
                           check=True, capture_output=True, text=True).stdout.split("\0")
    modules = {}
    for name in files:
        if name == "go.mod" or name.endswith("/go.mod"):
            with open(name, encoding="utf-8") as source:
                modules[name.rpartition("/")[0]] = re.search(r"^module (\S+)", source.read(), re.M).group(1)
    packages = set(LIBRARY_PACKAGES.split())
    words = set(LIBRARY.split()) | EXTRA
    call = re.compile(CONSTRUCTORS + LITERAL)
    for name in files:
        if not name.endswith(".go") or name.endswith("_test.go") or "/testdata/" in name or "test/" in name:
            continue
        directory = name.rpartition("/")[0]
        root = max((m for m in modules if directory == m or directory.startswith(m + "/")), key=len)
        packages.add(modules[root] + directory[len(root):])
        base = directory.rpartition("/")[2]
        if re.fullmatch(r"[a-z][a-z0-9]+", base):
            words.add(base)
        with open(name, encoding="utf-8") as source:
            text = without_comments(source.read())
        for pattern in (call, MESSAGE):
            for match in pattern.finditer(text):
                words.update(words_of(match.group(1)[1:-1]))
        words.update(code for code in CODE.findall(text) if len(code) <= 64)
        words.update(code for codes in CODES.findall(text) for code in codes.split() if "_" in code and len(code) <= 64)
    words -= DENY
    return {
        "shared/redact/gopackages.txt": "".join(package + "\n" for package in sorted(packages)),
        "shared/redact/errorwords.txt": "".join(word + "\n" for word in sorted(words) if word.isascii()),
    }


def main():
    outputs = generate()
    if "--check" in sys.argv[1:]:
        stale = []
        for path, text in outputs.items():
            with open(path, encoding="ascii") as source:
                if source.read() != text:
                    stale.append(path)
        if stale:
            sys.exit(f"{', '.join(stale)} out of date: run python3 tools/error-words.py and review the diff")
        return
    for path, text in outputs.items():
        with open(path, "w", encoding="ascii") as out:
            out.write(text)


if __name__ == "__main__":
    main()
