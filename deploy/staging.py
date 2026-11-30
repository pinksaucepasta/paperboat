#!/usr/bin/env python3
"""R-04 staging control plane on the staging host: own Compose project, own PostgreSQL, own ports, never prod.

Run from the build host; each remote step uses SSH to the configured staging host (STAGING_HOST). Subcommands:
  build-edge | build-relay <commit>  the same for paperboat-edge / paperboat-relay:stg-<short> (staging runs main's edge and relay)
  build <commit>       build paperboat-server:stg-<short> natively (arm64) on the staging host from that commit
  init                 write the stack's files and secrets (kept on rerun); WorkOS ids and the Cloudflare DNS token
                       are read from the production server env over ssh and never printed
  up <image>           start the stack on that image (migrate first), wait for /readyz; build and up refuse a commit/image that is not on origin/main
  grant                give usr_staging a paid Pro workspace (test data)
  dns                  ensure regional and public wildcard DNS
  seed                 account, paid entitlement and a console session for the staging test account (idempotent)
  enroll <name>        print one machine enrollment token on stdout only (TOKEN_CMD for tools/probe/canary-setup.sh)
  edge <image>         register and run the managed staging edge (carrier on TCP 18445); it also holds the host's TCP 443
                       and 80 and the first public TCP tunnel ports. STAGING_PUBLIC_TCP_IDLE_SECONDS (60-86400) shortens
                       the public TCP/TLS idle limit; unset keeps the edge's default. STAGING_EDGE_HOST_WEB=0 leaves host
                       443 and 80 to another service (18446, 18447 and the public TCP ports stay published)
  edge-b <image>       the same for a second managed edge (carrier on TCP 18455, HTTPS probe port 18456; high ports only)
  relay <image>          register and run a staging relay (DERP/WSS on TCP 18444, reachable from outside the staging host) for the staging account
  reset                new empty database from main's migrations (refuses an image not on origin/main); the regional certificate is kept
  check                applied migrations must equal main's set at the running image's commit (also run by up and reset)
  status | down | logs
The API is https://<region>.<regional domain>:<port>, served by the server itself (regional TLS with a Let's
Encrypt wildcard, DNS-01 on the dev zone), the same way a production regional node serves its name.
"""
import base64, datetime, hashlib, io, json, os, re, secrets, subprocess, sys, tarfile, time, urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent
REPO = ROOT.parent
sys.path.insert(0, str(REPO / 'tools/device-smoke'))
sys.path.insert(0, str(ROOT))
from dev_targets import get_setting
import main_commit

HOST = os.environ.get("STAGING_HOST") or get_setting("staging_host")
PROD = os.environ.get("STAGING_PROD_HOST") or get_setting("deployment_host")
DIR = "pb-release-staging"                     # on HOST, relative to its home
REGION, INSTANCE = get_setting("staging_region", "staging"), "slot-01"
# "pub2", not "pub": Let's Encrypt's duplicate-certificate limit (per exact name set, per week) refused *.pub.stg after
# many staging resets (issuer_rate_limited, 2026-11-27); a new name set issues at once. Bump again if it recurs.
PUBLIC_LABEL = "pub2"
# The runtime wildcard (*.rt.stg) hit the same duplicate limit; previews dial machine-<id>.<runtime base> and fail
# without it (L41), so the runtime names moved to a new name set as well.
RUNTIME_LABEL = "rt2"
# The regional domain is "stg." under the production API host's parent domain (read from the prod server env at init,
# kept in the stack's .env): no domain is written in code.
PORT = int(os.environ.get("STAGING_PORT", "18443"))           # inside the staging host's open public range 10000-59999
LOOPBACK = 18091                                              # plain API on the staging host's loopback (seed, probes)
ACME = os.environ.get("STAGING_ACME_DIRECTORY", "https://acme-v02.api.letsencrypt.org/directory")
ACCOUNT_REF, DNS_REF = "secret://acme/account", "secret://cloudflare/dns"
# PAPERBOAT_CERT_SECRET_ names are derived from the references (tunnelcert.EnvironmentReferenceName).
ACCOUNT_ENV = "PAPERBOAT_CERT_SECRET_SECRET___ACME_ACCOUNT_27c59c1f5611"
DNS_ENV = "PAPERBOAT_CERT_SECRET_SECRET___CLOUDFLARE_DNS_f9b5f91598d2"
CERT_MASTER_REF = 'secret://staging/certificate-master'
CERT_MASTER_ENV = 'PAPERBOAT_CERT_SECRET_SECRET___STAGING_CERTIFICATE_MASTER_b0f655ac3c53'
CERT_DISTRIBUTION_REF = 'secret://staging/certificate-distribution'
CERT_DISTRIBUTION_ENV = 'PAPERBOAT_CERT_SECRET_SECRET___STAGING_CERTIFICATE_DISTRIBUTION_582a6e05e22a'


def read_remote_env(host, path):
    """Read env values only inside the consuming program; never shell-filter multiline secrets."""
    program = ("import json,shlex;from pathlib import Path;"
               f"p=Path({path!r}).expanduser();"
               "items=shlex.split(p.read_text(),comments=True) if p.exists() else [];"
               "print(json.dumps(dict(item.split('=',1) for item in items if '=' in item)))")
    return json.loads(ssh(host, 'python3 -c ' + shell_quote(program)))


def read_remote_secret(host, path):
    program = f"from pathlib import Path;print(Path({path!r}).expanduser().read_text().strip())"
    return ssh(host, 'python3 -c ' + shell_quote(program)).strip()


def fixture_credentials():
    """Random fixture authority stays private on staging; source code contains no usable cookie."""
    program = """import json,os,secrets
from pathlib import Path
p=Path('.fixture-auth.json')
if not p.exists():
    with open(p,'x',opener=lambda path,flags:os.open(path,flags,0o600)) as f:
        json.dump({'session':secrets.token_urlsafe(48),'csrf':secrets.token_urlsafe(48)},f)
if p.stat().st_mode & 0o077:
    raise SystemExit('staging fixture authority must be owner-only')
print(p.read_text())
"""
    return json.loads(remote('python3 -c ' + shell_quote(program)))


def api_url():
    return f"https://{REGION}.{domain()}:{PORT}"


def domain():
    got = os.environ.get("STAGING_DOMAIN") or read_remote_env(HOST, "~/" + DIR + "/.env").get("PAPERBOAT_STAGING_DOMAIN", "")
    if not got:
        raise SystemExit("staging: no staging domain; run `staging.py init` first")
    return got


def ssh(host, script, stdin=None, check=True, tail=300):
    done = subprocess.run(["ssh", "-o", "BatchMode=yes", host, script], input=stdin, capture_output=True, text=True, timeout=900)
    if check and done.returncode:
        raise SystemExit(f"staging: `{script[:80]}` on {host} failed (exit {done.returncode}): {done.stderr.strip()[-tail:]}")
    return done.stdout


def remote(script, **kw):
    return ssh(HOST, f"cd ~/{DIR} && {script}", **kw)


def new_acme_key():
    ec = subprocess.run(["openssl", "ecparam", "-genkey", "-name", "prime256v1"], capture_output=True, check=True).stdout
    return subprocess.run(["openssl", "pkcs8", "-topk8", "-nocrypt"], input=ec, capture_output=True, check=True).stdout.decode()


def build_env(existing, prod):
    """The staging server.env: existing random secrets are kept, production credentials are copied in memory."""
    keep = lambda k, make: existing.get(k) or make()
    api, DOMAIN = api_url(), domain()
    sub = lambda name: f"{name}.{DOMAIN}"
    public_base = sub(PUBLIC_LABEL)
    workos = lambda f: read_remote_secret(PROD, f"/opt/paperboat/secrets/{f}")
    control_credential = keep("PAPERBOAT_EDGE_CONTROL_CREDENTIAL", lambda: secrets.token_urlsafe(48))
    env = {
        "PAPERBOAT_ENV": "development", "PAPERBOAT_DATABASE_DRIVER": "postgres",
        "PAPERBOAT_DATABASE_DSN": f"postgres://postgres:{keep_password(existing)}@postgres:5432/paperboat_staging?sslmode=disable",
        "PAPERBOAT_HTTP_ADDRESS": "0.0.0.0:8080", "PAPERBOAT_PUBLIC_BASE_URL": api,
        "PAPERBOAT_OPERATOR_EMAIL": prod.get("PAPERBOAT_OPERATOR_EMAIL", ""),
        "PAPERBOAT_WORKOS_CLIENT_ID": existing.get("PAPERBOAT_WORKOS_CLIENT_ID") or workos("paperboat_workos_client_id"),
        "PAPERBOAT_WORKOS_API_KEY": existing.get("PAPERBOAT_WORKOS_API_KEY") or workos("paperboat_workos_api_key"),
        "PAPERBOAT_SESSION_KEYS": keep("PAPERBOAT_SESSION_KEYS", lambda: secrets.token_urlsafe(48)),
        "PAPERBOAT_ENCRYPTION_KEY": keep("PAPERBOAT_ENCRYPTION_KEY", lambda: secrets.token_urlsafe(48)),
        # without fixed mint keys every restart invalidates every machine identity (401 machine_identity_invalid)
        "PAPERBOAT_MINT_SIGNING_KEYS": keep("PAPERBOAT_MINT_SIGNING_KEYS", lambda: "staging1:" + secrets.token_urlsafe(32)),
        "PAPERBOAT_MINT_ACTIVE_KEY_ID": "staging1",
        # mounts the edge control endpoints (/v1/edge/*, /v1/nodes/*); without it every edge gets 404
        "PAPERBOAT_EDGE_CONTROL_CREDENTIAL": control_credential,
        "PAPERBOAT_RELEASE_DIRECTORY": "/srv/paperboat-releases", "PAPERBOAT_RELEASE_BASE_URL": api,
        "PAPERBOAT_CLI_VERIFICATION_URL": api + "/cli", "PAPERBOAT_MACHINES_URL": api + "/machines",
        "PAPERBOAT_BROWSER_LOGIN_ORIGIN": api,
        "PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN": sub("loc"), "PAPERBOAT_PREVIEW_BASE_DOMAIN": public_base,
        "PAPERBOAT_TUNNEL_BASE_DOMAIN": public_base, "PAPERBOAT_RUNTIME_BASE_DOMAIN": sub(RUNTIME_LABEL),
        "PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS": "true",
        # production's setting; the default (disabled) refuses every config sync credential with 401 credential_invalid
        "PAPERBOAT_CONFIG_SYNC_MODE": "leased_writes",
        "PAPERBOAT_SENTRY_REGION": REGION, "PAPERBOAT_SENTRY_INSTANCE": INSTANCE,
        "PAPERBOAT_REGIONAL_DOMAIN": DOMAIN, "PAPERBOAT_REGIONAL_DNS_ZONE_ID": prod["PAPERBOAT_CERTIFICATES_DNS_ZONE_ID"],
        "PAPERBOAT_REGIONAL_HTTPS_ADDRESS": f":{PORT}",
        "PAPERBOAT_CERTIFICATES_ENABLED": "true", "PAPERBOAT_CERTIFICATES_ISSUER": "acme",
        "PAPERBOAT_CERTIFICATES_OWNER_ID": f"staging-{REGION}-{INSTANCE}",
        "PAPERBOAT_CERTIFICATES_DNS_PROVIDER": "cloudflare",
        "PAPERBOAT_CERTIFICATES_DNS_ZONE_ID": prod["PAPERBOAT_CERTIFICATES_DNS_ZONE_ID"],
        "PAPERBOAT_CERTIFICATES_PUBLIC_DNS_ZONE_ID": prod["PAPERBOAT_CERTIFICATES_DNS_ZONE_ID"],
        "PAPERBOAT_CERTIFICATES_CHALLENGE_ZONE": sub("acme"),
        "PAPERBOAT_CERTIFICATES_DNS_WRITE_BASE": DOMAIN,
        "PAPERBOAT_CERTIFICATES_CAA_RESOLVER": "1.1.1.1:53",
        "PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE": CERT_MASTER_REF,
        "PAPERBOAT_CERTIFICATES_DISTRIBUTION_CREDENTIAL_REFERENCE": CERT_DISTRIBUTION_REF,
        CERT_MASTER_ENV: keep(CERT_MASTER_ENV, lambda: secrets.token_urlsafe(48)),
        CERT_DISTRIBUTION_ENV: control_credential,
        "PAPERBOAT_CERTIFICATES_DIRECTORY_URL": ACME, "PAPERBOAT_CERTIFICATES_ACCOUNT_KEY_REFERENCE": ACCOUNT_REF,
        "PAPERBOAT_CERTIFICATES_DNS_TOKEN_REFERENCE": DNS_REF,
        DNS_ENV: existing.get(DNS_ENV) or prod[DNS_ENV],
        ACCOUNT_ENV: existing.get(ACCOUNT_ENV) or new_acme_key(),
    }
    return "".join(f"{k}='{v}'\n" if "\n" in v else f"{k}={v}\n" for k, v in env.items())


def keep_password(existing):
    return existing.get("_postgres_password") or secrets.token_hex(24)


def read_existing():
    env = read_remote_env(HOST, "~/" + DIR + "/server.env")
    pw = read_remote_secret(HOST, "~/" + DIR + "/secrets/postgres_password") if env else ""
    if pw:
        env["_postgres_password"] = pw
    return env


def init():
    existing = read_existing()
    prod = read_remote_env(PROD, "/opt/paperboat/server.env")
    parent = prod["PAPERBOAT_PUBLIC_BASE_URL"].split("://", 1)[1].split("/")[0].split(":")[0].split(".", 1)[1]
    os.environ.setdefault("STAGING_DOMAIN", "stg." + parent)
    prod = {k: v for k, v in prod.items() if k in ("PAPERBOAT_OPERATOR_EMAIL", "PAPERBOAT_CERTIFICATES_DNS_ZONE_ID", DNS_ENV)}
    password = keep_password(existing)
    existing["_postgres_password"] = password
    ssh(HOST, f"mkdir -p ~/{DIR}/secrets ~/{DIR}/releases ~/{DIR}/{EDGE_TRUST} && chmod 700 ~/{DIR} ~/{DIR}/secrets")
    remote("umask 077 && cat > server.env", stdin=build_env(existing, prod))
    remote("umask 077 && cat > secrets/postgres_password", stdin=password)
    remote("cat > compose.yaml", stdin=(ROOT / "staging.compose.yaml").read_text())
    remote("umask 077 && cat > .env", stdin=f"PAPERBOAT_STAGING_PROJECT=pb-release-staging\nPAPERBOAT_POSTGRES_IMAGE=postgres:17\n"
           f"PAPERBOAT_STAGING_API_PORT={LOOPBACK}\nPAPERBOAT_STAGING_HTTPS_PORT={PORT}\nPAPERBOAT_STAGING_DOMAIN={os.environ['STAGING_DOMAIN']}\n"
           + (f"PAPERBOAT_SERVER_IMAGE={existing_image()}\n"))
    print(json.dumps({"ok": True, "api": api_url(), "dns": ensure_dns(prod)}))


def ensure_dns(prod):
    """Regional and shared public wildcard A and AAAA records; never per-publication DNS. The AAAA record is written
    only when the host has a global IPv6 address."""
    address = ssh(HOST, "curl -s -m10 https://api.ipify.org").strip()
    address6 = ssh(HOST, "curl -6 -s -m10 https://api6.ipify.org || true").strip()
    try:
        import ipaddress
        address6 = str(ipaddress.IPv6Address(address6)) if ipaddress.IPv6Address(address6).is_global else ""
    except ValueError:
        address6 = ""
    zone, name = prod["PAPERBOAT_CERTIFICATES_DNS_ZONE_ID"], f"{REGION}.{domain()}"
    def api(method, path, body=None):
        request = urllib.request.Request("https://api.cloudflare.com/client/v4" + path, method=method, headers={
            "Authorization": "Bearer " + prod[DNS_ENV], "Content-Type": "application/json"}, data=json.dumps(body).encode() if body else None)
        return json.load(urllib.request.urlopen(request, timeout=20))["result"]
    names = [name, f"*.{PUBLIC_LABEL}.{domain()}"]
    published = {}
    for kind, value in (("A", address), ("AAAA", address6)):
        for name in names if value else []:
            have = api("GET", f"/zones/{zone}/dns_records?type={kind}&name={name}")
            published[f"{kind} {name}"] = value
            if have and have[0]["content"] == value and not have[0]["proxied"]:
                continue
            record = {"type": kind, "name": name, "content": value, "ttl": 60, "proxied": False}
            if have:
                api("PUT", f"/zones/{zone}/dns_records/{have[0]['id']}", record)
            else:
                api("POST", f"/zones/{zone}/dns_records", record)
    return published


def dns():
    print(json.dumps(ensure_dns(read_remote_env(PROD, "/opt/paperboat/server.env"))))


def grant():
    sql("INSERT INTO billing_workspaces(id,user_id,product_code,state,quantity,period_start,period_end) "
        "VALUES('bw_staging','usr_staging','pro-monthly','active',1,now(),now()+interval '30 days') "
        "ON CONFLICT(user_id) DO UPDATE SET product_code=excluded.product_code,state='active',"
        "quantity=1,period_start=excluded.period_start,period_end=excluded.period_end,updated_at=now()")
    print("usr_staging: paid Pro test grant, 1000 live publications, 30 days")


def existing_image():
    out = read_remote_env(HOST, "~/" + DIR + "/.env").get("PAPERBOAT_SERVER_IMAGE", "")
    return out or "paperboat-server:unset"


def source_archive(commit):
    """(short, full, tar) of the image's source: the repository root of that commit, without the console, marketing and tools
    (README 'Building and deploying images'). git archive's pathspec is relative to the directory it runs in, so it runs at the root."""
    git = lambda *args: subprocess.run(["git", *args], capture_output=True, check=True, cwd=REPO).stdout
    full = git("rev-parse", commit).decode().strip()
    short = git("rev-parse", "--short", full).decode().strip()
    return short, full, git("archive", full, "--", *main_commit.CONTEXT)


def require_main(full, what):
    """Every image staging builds or runs is from origin/main (main_commit.py). This also keeps migrations final: a branch's may be
    renumbered before they land, and goose compares only numbers (2026-11-18: staging applied a branch's 421/422, main later reused the
    numbers, and the real objects were never created)."""
    try:
        main_commit.require(full, REPO)
    except main_commit.NotOnMain as error:
        raise SystemExit(f"staging: {what} is refused: {error}. Land the change on main, then build from that commit; staging never "
                         "runs or migrates from a branch.") from None


def build(commit, target="server"):
    """Build paperboat-<target>:stg-<short> (server, edge or relay) on HOST, only from a commit on origin/main."""
    dockerfile = {"server": "server/deploy/Dockerfile", "edge": "edge/deploy/Dockerfile", "relay": "relay/deploy/Dockerfile"}[target]
    short, full, tar = source_archive(commit)
    require_main(full, "the commit")
    src = f"pb-stg-src-{short}"
    done = subprocess.run(["ssh", "-o", "BatchMode=yes", HOST, f"rm -rf ~/{src} && mkdir ~/{src} && tar x -C ~/{src}"], input=tar, capture_output=True, timeout=300)
    if done.returncode:
        raise SystemExit(f"staging: copying the source to {HOST} failed: {done.stderr.decode()[-300:]}")
    image = f"paperboat-{target}:stg-{short}"
    # The Dockerfile accepts only YYYY.MM.DD.N: a staging build is today's date with a high N derived from the commit, never a release number.
    version = datetime.datetime.now(datetime.timezone.utc).strftime("%Y.%m.%d") + f".{900000 + int(full[:5], 16) % 100000}"
    # The build log stays on the host (~/pb-stg-build.log); a failure prints its last lines: the compiler error, not just 'exit code 1'.
    ssh(HOST, f"cd ~/{src} && nice -n 10 docker build --progress=plain --build-arg PAPERBOAT_VERSION={version} --build-arg PAPERBOAT_COMMIT={full} "
              f"-t {image} -f {dockerfile} . > ~/pb-stg-build.log 2>&1; rc=$?; rm -rf ~/{src}; "
              f"[ $rc = 0 ] || {{ grep -v -E '^#[0-9]+ (DONE|CACHED|sha256)' ~/pb-stg-build.log | tail -25 >&2; }}; exit $rc", tail=2500)
    print(image)


def image_revision(image):
    """The commit the image was built from, refused unless it is on origin/main (every deploy and migrate of an image checks this)."""
    revision = ssh(HOST, f"docker image inspect {image} --format '{{{{index .Config.Labels \"org.opencontainers.image.revision\"}}}}'").strip()
    require_main(revision or "0" * 40, f"the image {image} (revision {revision or 'unknown'})")
    return revision


def checked_image(image, container):
    """image_revision(image), except a rollback: `image` is the one this container ran immediately before (recorded in
    ~/DIR/<container>.previous-image when it was replaced), which skips the main check with a loud warning. Records the
    running image as the previous one before it is replaced."""
    record = f"~/{DIR}/{container}.previous-image"
    previous = ssh(HOST, f"cat {record} 2>/dev/null", check=False).strip()
    if previous and image == previous:
        print(f"staging: WARNING: rolling {container} back to {image}, the image it ran immediately before; its revision is "
              "NOT checked against origin/main", file=sys.stderr, flush=True)
    else:
        image_revision(image)
    running = ssh(HOST, f"docker inspect -f '{{{{.Config.Image}}}}' {container} 2>/dev/null", check=False).strip()
    if running and running != image and re.fullmatch(r"[A-Za-z0-9._/:@-]+", running):
        ssh(HOST, f"echo {running} > {record}")


def main_migrations(revision):
    """{version: sha256 of the file} for the migrations main holds at `revision` (server/internal/db/migrations/NNN_name.sql)."""
    tar = subprocess.run(["git", "archive", revision, "--", "server/internal/db/migrations"], capture_output=True, check=True, cwd=REPO).stdout
    with tarfile.open(fileobj=io.BytesIO(tar)) as files:
        return {int(m.name.rsplit("/", 1)[1].split("_", 1)[0]): hashlib.sha256(files.extractfile(m).read()).hexdigest()
                for m in files.getmembers() if m.isfile() and m.name.endswith(".sql")}


HASH_TABLE = "staging_guard.migration_files"


def create_hash_table():
    """Staging-only record of each applied migration file's SHA-256 (a schema the server never touches); made on the empty database."""
    remote("docker compose exec -T postgres psql -U postgres -d paperboat_staging -v ON_ERROR_STOP=1 -c 'CREATE SCHEMA staging_guard' "
           f"-c 'CREATE TABLE {HASH_TABLE} (version bigint PRIMARY KEY, sha256 text NOT NULL)'")


def applied_versions():
    return {int(v) for v in sql("SELECT version_id FROM paperboat.goose_db_version WHERE is_applied AND version_id > 0").split()}


def record_migration_hashes(revision):
    """At apply time: every applied version not yet recorded gets the hash of main's file at the image's commit (the commit is on main and
    the image was built from it, so that file is what migrate ran). Missing table = a database not made by `reset`."""
    if sql(f"SELECT to_regclass('{HASH_TABLE}') IS NOT NULL").strip() != "t":
        raise SystemExit("staging: the migration-hash table is missing, so applied files cannot be verified. Run `staging.py reset`.")
    recorded = {int(v) for v in sql(f"SELECT version FROM {HASH_TABLE}").split()}
    files = main_migrations(revision)
    rows = [f"({v},'{files[v]}')" for v in sorted(applied_versions() - recorded) if v in files]
    if rows:
        sql(f"INSERT INTO {HASH_TABLE} (version, sha256) VALUES " + ",".join(rows))


def require_main_migrations(revision):
    """Staging's applied goose versions equal main's set at the running revision and each applied file still has the hash recorded when it
    was applied. An unknown version came from a branch, a missing one is a skipped migration, a changed one is a number reused with other
    contents (goose compares numbers only). Either way the database is rebuilt with `reset`, never patched."""
    applied, expected = applied_versions(), main_migrations(revision)
    recorded = dict(line.split("|") for line in sql(f"SELECT version, sha256 FROM {HASH_TABLE}").split())
    unknown, missing = sorted(applied - set(expected)), sorted(set(expected) - applied)
    changed = sorted(v for v in applied if recorded.get(str(v)) != expected.get(v))
    if unknown or missing or changed:
        raise SystemExit(f"staging: applied migrations differ from main at {revision[:9]}: not on main {unknown}, missing {missing}, "
                         f"changed or unrecorded {changed}. Run `staging.py reset` to rebuild the database from main's migrations.")


def up(image):
    revision = image_revision(image)
    remote(f"sed -i 's|^PAPERBOAT_SERVER_IMAGE=.*|PAPERBOAT_SERVER_IMAGE={image}|' .env && docker compose up -d --remove-orphans")
    wait_ready()
    record_migration_hashes(revision)
    require_main_migrations(revision)
    print(json.dumps(status()))


def wait_ready(seconds=180):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        if remote(f"curl -s -m3 -o /dev/null -w '%{{http_code}}' http://127.0.0.1:{LOOPBACK}/readyz", check=False).strip() == "200":
            return
        time.sleep(3)
    raise SystemExit("staging: the server did not answer /readyz within 3 minutes; run `staging.py logs`")


def status():
    version = remote(f"curl -s -m5 http://127.0.0.1:{LOOPBACK}/v1/server-version", check=False).strip()
    cert = remote("docker compose exec -T postgres psql -U postgres -d paperboat_staging -Atc "
                  "\"select count(*) from paperboat.control_server_node_acme_cache where key='regional-wildcard'\"", check=False).strip()
    return {"server_version": version[:200], "regional_certificate_stored": cert == "1",
            "api": api_url(), "image": existing_image()}


def sql(statement):
    return remote("docker compose exec -T -e PGOPTIONS=-csearch_path=paperboat,public postgres psql -U postgres -d paperboat_staging -v ON_ERROR_STOP=1 -Atc " + shell_quote(statement))


def shell_quote(text):
    return "'" + text.replace("'", "'\\''") + "'"


def seed():
    authority = fixture_credentials()
    session, csrf = authority["session"], authority["csrf"]
    sha = lambda v: subprocess.run(["sha256sum"], input=v.encode(), capture_output=True, check=True).stdout.split()[0].decode()
    sql("INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('usr_staging','workos_staging','staging@example.test','active') ON CONFLICT DO NOTHING")
    sql("INSERT INTO paperboat.user_machine_entitlements (id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) "
        "VALUES ('ume_staging','usr_staging','sub_staging','connected-test','active',64,1099511627776,now()-interval '1 hour',now()+interval '30 days') "
        "ON CONFLICT (id) DO UPDATE SET current_period_start=excluded.current_period_start, current_period_end=excluded.current_period_end, state='active'")
    sql("INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at,workos_session_id,workos_access_expires_at) "
        f"VALUES('session_staging','usr_staging','{sha(session)}','{sha(csrf)}',now()+interval '30 days','session_staging',now()+interval '30 days') "
        "ON CONFLICT (id) DO UPDATE SET session_hash=excluded.session_hash, csrf_hash=excluded.csrf_hash, expires_at=excluded.expires_at, workos_access_expires_at=excluded.workos_access_expires_at")
    print(json.dumps({"ok": True, "account": "usr_staging"}))


def enroll(name):
    fixture_credentials()
    # Read cookies inside the remote process; never put credentials in curl/ssh argv.
    program = f"""import json,secrets,urllib.request,urllib.error
from pathlib import Path
c=json.loads(Path('.fixture-auth.json').read_text())
request=urllib.request.Request('http://127.0.0.1:{LOOPBACK}/v1/machine-enrollments',data=b'{{}}',headers={{
 'Cookie':'__Host-pb-session='+c['session']+'; __Host-pb-csrf='+c['csrf'],
 'X-CSRF-Token':c['csrf'],'Origin':{api_url()!r},'Content-Type':'application/json',
 'Idempotency-Key':'staging-'+secrets.token_hex(16)}})
try:
 with urllib.request.urlopen(request,timeout=20) as response: print(response.read().decode())
except urllib.error.HTTPError as error:
 print(json.dumps({{'http_status':error.code}}))
"""
    out = remote('python3 -c ' + shell_quote(program))
    try:
        data = json.loads(out)["data"]["bootstrap_token"]
    except (ValueError, KeyError, TypeError):
        raise SystemExit(f"staging: enrollment for {name} was refused (run `staging.py seed` first)")
    sys.stdout.write(data)


EDGE_QUIC_PORT = 18448  # UDP is closed on the host; the config still needs a distinct QUIC port
EDGE_PORT = 18445   # carrier TCP (inside the staging host's open 10000-59999 range); the prod edge keeps 80/443/7272-7275
EDGE_NAME, EDGE_DIR = "pb-stg-edge", "edge"
EDGE_TRUST = "edge-trust"  # certificates of the staging edges, read by the server (compose mounts it)
# Published for public TCP tunnels. The server hands out the lowest free port of shared/edgeports' public range, so its
# first ports cover staging; publishing the whole range would start one docker-proxy per port and take staging's own ports.
EDGE_PUBLIC_TCP_PORTS = "10000-10049"


def carrier_certificate(host):
    """Self-signed Ed25519 carrier certificate for HOST: (cert PEM, key PEM, SHA-256 hex of its SubjectPublicKeyInfo = the node's tls_spki_sha256 pin)."""
    from cryptography import x509
    from cryptography.hazmat.primitives import serialization
    from cryptography.hazmat.primitives.asymmetric import ed25519
    from cryptography.x509.oid import NameOID
    key = ed25519.Ed25519PrivateKey.generate()   # the carrier certificate must be Ed25519
    name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, host)])
    now = datetime.datetime.now(datetime.timezone.utc)
    cert = (x509.CertificateBuilder().subject_name(name).issuer_name(name).public_key(key.public_key()).serial_number(x509.random_serial_number())
            .not_valid_before(now - datetime.timedelta(minutes=5)).not_valid_after(now + datetime.timedelta(days=365))
            .add_extension(x509.SubjectAlternativeName([x509.DNSName(host)]), critical=False).sign(key, None))
    pin = hashlib.sha256(cert.public_key().public_bytes(serialization.Encoding.DER, serialization.PublicFormat.SubjectPublicKeyInfo)).hexdigest()
    return (cert.public_bytes(serialization.Encoding.PEM).decode(),
            key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()).decode(), pin)


def sealed_credential(credential):
    """secrets.Encrypt: AES-256-GCM, key = sha256(PAPERBOAT_ENCRYPTION_KEY), 12-byte nonce first; hex."""
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM
    sealing = read_remote_env(HOST, "~/" + DIR + "/server.env")["PAPERBOAT_ENCRYPTION_KEY"]
    nonce = os.urandom(12)
    return (nonce + AESGCM(hashlib.sha256(sealing.encode()).digest()).encrypt(nonce, credential.encode(), None)).hex()


# The second managed staging edge (`edge-b`): another node with its own installation, container, state and ports, so
# a rename can be proved on both edges. The platform wildcard certificate is distributed to every ready managed edge.
EDGE_B = {"node": "stg_managed_edge_b", "pool": "stg_managed_pool_b", "name": "pb-stg-edge-b", "dir": "edge-b", "port": 18455, "quic": 18458, "https": 18456, "http": 18457}


def edge(image, second=False):
    """Managed staging edge, authenticated like operatorinfra.MutateNode(enroll).
    Unchanged deployments keep their running process and certificate distribution epoch.
    Managed ingress uses container port 443. Public URLs and public TCP tunnels carry no edge-specific port and the public
    wildcard names the host, so the first edge alone also holds host 443, 80 and EDGE_PUBLIC_TCP_PORTS; host port 18446
    (18456 for the second edge) reaches one named edge. STAGING_EDGE_HOST_WEB=0 skips host 443 and 80 (public URLs then
    reach the edge only on 18446). No HTTP/3 (UDP is closed)."""
    idle = os.environ.get("STAGING_PUBLIC_TCP_IDLE_SECONDS", "")
    # Refused here, before the running edge is removed: the edge itself would only fail at its next start.
    if idle and not (idle.isascii() and idle.isdigit() and 60 <= int(idle) <= 86400):
        raise SystemExit("staging: STAGING_PUBLIC_TCP_IDLE_SECONDS must be whole seconds from 60 to 86400")
    host_web = os.environ.get("STAGING_EDGE_HOST_WEB", "")
    if host_web not in ("", "0", "1"):
        raise SystemExit("staging: STAGING_EDGE_HOST_WEB must be 0 or 1")
    EDGE_NAME, EDGE_DIR, EDGE_PORT, EDGE_QUIC_PORT = globals()["EDGE_NAME"], globals()["EDGE_DIR"], globals()["EDGE_PORT"], globals()["EDGE_QUIC_PORT"]
    https_port, http_port, edge_node = 18446, 18447, "stg_managed_edge"
    # One installation (and its pool) per node, as a claim makes it: the server finds a node by its installation's
    # runtime credential, so a shared one hands the first edge's authority to whichever edge registered last.
    install = "stg_managed_pool"
    # A machine carries to a second edge only in another failure domain (runtimeattachment/service.go).
    failure_domain = REGION
    if second:
        EDGE_NAME, EDGE_DIR, EDGE_PORT, EDGE_QUIC_PORT = EDGE_B["name"], EDGE_B["dir"], EDGE_B["port"], EDGE_B["quic"]
        https_port, http_port, edge_node = EDGE_B["https"], EDGE_B["http"], EDGE_B["node"]
        install = EDGE_B["pool"]
        failure_domain = REGION + "-b"
    checked_image(image, EDGE_NAME)
    from cryptography.hazmat.primitives import serialization
    from cryptography.hazmat.primitives.asymmetric import ed25519
    host = f"{REGION}.{domain()}"
    api = api_url()
    public_base = f"{PUBLIC_LABEL}.{domain()}"
    b64 = lambda raw: base64.urlsafe_b64encode(raw).decode().rstrip("=")
    seed = ed25519.Ed25519PrivateKey.generate()
    raw_seed = seed.private_bytes(serialization.Encoding.Raw, serialization.PrivateFormat.Raw, serialization.NoEncryption())
    raw_pub = seed.public_key().public_bytes(serialization.Encoding.Raw, serialization.PublicFormat.Raw)
    cert_pem, key_pem, pin = carrier_certificate(host)
    node = edge_node
    credential, usage = secrets.token_urlsafe(32), "managed:" + node
    # Keep the carrier pin and runtime authority stable across edge() reruns.
    existing = remote(f"test -f {EDGE_DIR}/managed && echo yes", check=False).strip() == "yes"
    if existing:
        credential = read_remote_secret(HOST, f"~/{DIR}/{EDGE_DIR}/runtime.credential")
        key = json.loads(read_remote_secret(HOST, f"~/{DIR}/{EDGE_DIR}/usage.key"))
        signing = base64.urlsafe_b64decode(key["private_key"] + "==")
        raw_seed, raw_pub = signing[:32], signing[32:]
        cert_pem = read_remote_secret(HOST, f"~/{DIR}/{EDGE_DIR}/tls.crt") + "\n"
        key_pem = read_remote_secret(HOST, f"~/{DIR}/{EDGE_DIR}/tls.key") + "\n"
        from cryptography import x509
        public = x509.load_pem_x509_certificate(cert_pem.encode()).public_key()
        pin = hashlib.sha256(public.public_bytes(serialization.Encoding.DER,
            serialization.PublicFormat.SubjectPublicKeyInfo)).hexdigest()
    jwks = remote(f"curl -sf -m10 http://127.0.0.1:{LOOPBACK}/.well-known/jwks.json")
    publish = [f"{EDGE_PORT}:{EDGE_PORT}", f"{EDGE_QUIC_PORT}:{EDGE_QUIC_PORT}/udp", f"{https_port}:443", f"{http_port}:{http_port}"]
    if not second:
        # The range is bound to the host's routed IPv4 address: `tailscale serve` holds 10000 on the tailnet address,
        # which makes docker refuse a wildcard bind.
        route = remote("ip -4 route get 1.1.1.1").split()
        if "src" not in route[:-1]:
            raise SystemExit("staging: the staging host has no routed IPv4 address")
        source = route[route.index("src") + 1]
        publish += ["443:443", f"80:{http_port}"] if host_web != "0" else []
        publish.append(f"{source}:{EDGE_PUBLIC_TCP_PORTS}:{EDGE_PUBLIC_TCP_PORTS}")
    published = " ".join(publish)
    files = {
        "runtime.credential": credential, "jwks.json": jwks,
        "revocations.json": json.dumps({"jtis": [], "environments": [], "connector_generations": [], "key_ids": []}),
        "usage.key": json.dumps({"key_id": usage, "edge_node_id": node, "private_key": b64(raw_seed + raw_pub)}),
        "tls.crt": cert_pem, "tls.key": key_pem,
        "deployment.json": json.dumps({
            "self_hosted": False, "browser_access_enabled": False, "control_url": api, "credential_issuer": api,
            "control_credential_file": "/state/runtime.credential", "control_ca_file": "", "jwks_file": "/state/jwks.json",
            "revocations_file": "/state/revocations.json", "usage_signing_key_file": "/state/usage.key",
            "infrastructure_tls_cert_file": "/state/tls.crt", "infrastructure_tls_key_file": "/state/tls.key",
            "connector_advertise_host": host, "carrier_tcp_listen_address": f"0.0.0.0:{EDGE_PORT}",
            "carrier_quic_listen_address": f"0.0.0.0:{EDGE_QUIC_PORT}", "public_https_listen_address": "0.0.0.0:443",
            "private_https_listen_address": "127.0.0.1:7279", "public_http_listen_address": f"0.0.0.0:{http_port}",
            "preview_base_domain": public_base, "tunnel_base_domain": public_base,
            "runtime_base_domain": f"{RUNTIME_LABEL}.{domain()}",
            "trusted_proxy_cidrs": [], "public_routes": [], "node_capacity": 2048, "control_interval": 5_000_000_000,
            "control_timeout": 5_000_000_000, "max_body_bytes": 52428800, "max_header_bytes": 32768,
            **({"public_tcp_idle_timeout": int(idle) * 1_000_000_000} if idle else {})}),
    }
    # Compare only launch inputs in memory; never print credentials or their files.
    desired = hashlib.sha256((files["deployment.json"] + credential + image + published).encode()).hexdigest()
    program = f"""import hashlib,json,subprocess
from pathlib import Path
try:
 c=json.loads(subprocess.check_output(['docker','inspect',{EDGE_NAME!r}]))[0]
 p=Path({EDGE_DIR!r})
 digest=hashlib.sha256((p.joinpath('deployment.json').read_text()+p.joinpath('runtime.credential').read_text()+c['Config']['Image']+(c['Config'].get('Labels') or {{}}).get('pb.publish','')).encode()).hexdigest()
 print(digest if c['State']['Running'] else '')
except (OSError,subprocess.CalledProcessError,KeyError):
 print('')
"""
    unchanged = remote('python3 -c ' + shell_quote(program)).strip() == desired
    if not unchanged:
        remote(f"docker rm -f {EDGE_NAME} >/dev/null 2>&1; mkdir -p -m 700 {EDGE_DIR}")
        for filename, content in files.items():
            remote(f"umask 077 && cat > {EDGE_DIR}/{filename}", stdin=content)
        remote(f"mkdir -p {EDGE_TRUST} && cat > {EDGE_TRUST}/{node}.crt", stdin=cert_pem)
        remote(f"touch {EDGE_DIR}/managed && chmod 600 {EDGE_DIR}/managed")
    sealed = sealed_credential(credential)
    sql(f"INSERT INTO operator_regions(id,display_name,enabled) VALUES('{REGION}','Staging',true) "
        "ON CONFLICT(id) DO UPDATE SET enabled=true")
    sql(f"INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,state,region,failure_domain,"
        f"roles,transports,capacity_observed_at,registry_expires_at,tls_spki_sha256) VALUES('{node}','{install}','1.0','initial_fixture','{host}',{EDGE_PORT},{EDGE_QUIC_PORT},'{host}',{EDGE_PORT},{EDGE_QUIC_PORT},"
        f"'registered','{REGION}','{failure_domain}',ARRAY['edge'],ARRAY['http2','http3'],now(),now()+interval '1 hour',decode('{pin}','hex')) "
        "ON CONFLICT(id) DO UPDATE SET "
        "edge_pool=excluded.edge_pool,failure_domain=excluded.failure_domain,carrier_endpoint_host=excluded.carrier_endpoint_host,carrier_endpoint_tcp_port=excluded.carrier_endpoint_tcp_port,"
        "carrier_endpoint_quic_port=excluded.carrier_endpoint_quic_port")
    # Paperboat's own edge = a global installation (what an admin-panel claim of pbh install records).
    sql(f"INSERT INTO selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) "
        f"VALUES('{install}','{node}',decode('{hashlib.sha256(node.encode()).hexdigest()}','hex'),decode('{hashlib.sha256(credential.encode()).hexdigest()}','hex'),decode('{sealed}','hex'),"
        f"'{EDGE_NAME}','tunnel','global','global','{install}',true) "
        "ON CONFLICT(id) DO UPDATE SET runtime_hash=excluded.runtime_hash,runtime_ciphertext=excluded.runtime_ciphertext,state='active'")
    sql("INSERT INTO selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) "
        "VALUES('account','usr_staging','tunnel','managed-only','{}') "
        "ON CONFLICT(scope_kind,scope_id,capability) DO UPDATE SET mode=excluded.mode,installation_ids=excluded.installation_ids")
    sql(f"INSERT INTO control_usage_verification_keys(key_id,edge_node_id,public_key,not_before,expires_at) "
        f"VALUES('{usage}','{node}',decode('{raw_pub.hex()}','hex'),now()-interval '1 minute',now()+interval '365 days') "
        "ON CONFLICT(key_id) DO NOTHING")
    args = f"-node-id {node} -edge-pool {install} -relay-id {node} -relay-region {REGION} -relay-name {EDGE_NAME} -health-address 127.0.0.1:7278 -deployment-config /state/deployment.json -state-path /state/state.json"
    network = remote("docker inspect -f '{{range $name, $_ := .NetworkSettings.Networks}}{{$name}}{{end}}' "
                     "pb-release-staging-server-1").strip()
    if not network or any(c.isspace() for c in network):
        raise SystemExit("staging: expected one staging server Docker network")
    if not unchanged:
        ports = " ".join(f"-p {mapping}" for mapping in publish)
        remote(f"docker run -d --name {EDGE_NAME} --restart unless-stopped --user 0:0 -v $PWD/{EDGE_DIR}:/state "
               f"--label pb.publish={shell_quote(published)} --network {shell_quote(network)} {ports} {image} {args}")
    networks = json.loads(remote(f"docker inspect -f '{{{{json .NetworkSettings.Networks}}}}' {EDGE_NAME}"))
    if network not in networks:
        remote(f"docker network connect {shell_quote(network)} {EDGE_NAME}")
        networks = json.loads(remote(f"docker inspect -f '{{{{json .NetworkSettings.Networks}}}}' {EDGE_NAME}"))
    address = networks[network]["IPAddress"]
    # The managed server dialer uses ingress IP:443: this container's own address, never the host's 443.
    import ipaddress
    ipaddress.IPv4Address(address)
    sql(f"UPDATE control_tunnel_nodes SET public_ingress_verified_at=now(),public_ingress_ipv4='{address}'::inet WHERE id='{node}'")
    end = time.monotonic() + 60
    while time.monotonic() < end:
        ready = sql(f"SELECT state='ready' AND ready AND last_heartbeat_at>now()-interval '30 seconds' "
                    f"FROM control_tunnel_nodes WHERE id='{node}'").strip()
        if ready == 't':
            return {"node": node, "pool": install, "ingress_ipv4": address, "unchanged": unchanged}
        time.sleep(2)
    print(remote(f"docker logs --tail 40 {EDGE_NAME} 2>&1"), file=sys.stderr)
    raise SystemExit("staging: managed edge did not become ready with a fresh heartbeat within 60 seconds")



RELAY_NAME, RELAY_DIR = "pb-stg-relay", "relay"
RELAY_TCP_PORT, RELAY_QUIC_PORT = 18444, 18449   # both inside the staging host's open 10000-59999 range; the QUIC (UDP) one is closed on the host


def relay(image):
    """Account-scoped self-hosted relay for usr_staging, as plain `docker run` (no pbh, no host firewall change). Machines outside the staging host
    (UDP dropped) reach it over its DERP/WSS carrier on TCP RELAY_TCP_PORT after the 5 s QUIC fallback. Registration mirrors the claim
    flow for capability 'relay' (server/internal/selfhost/enrollment.go); a relay needs no usage key and no 443 ingress probe."""
    from cryptography.hazmat.primitives import serialization
    from cryptography.hazmat.primitives.asymmetric import ed25519
    checked_image(image, RELAY_NAME)
    host, api = f"{REGION}.{domain()}", api_url()
    cert_pem, key_pem, pin = carrier_certificate(host)
    raw_pub = ed25519.Ed25519PrivateKey.generate().public_key().public_bytes(serialization.Encoding.Raw, serialization.PublicFormat.Raw)
    suffix = secrets.token_hex(6)
    install, node, credential = f"stg_relay_install_{suffix}", f"stg_relay_{suffix}", secrets.token_urlsafe(32)
    files = {"runtime.credential": credential, "jwks.json": remote(f"curl -sf -m10 http://127.0.0.1:{LOOPBACK}/.well-known/jwks.json"),
             "tls.crt": cert_pem, "tls.key": key_pem}
    remote(f"docker rm -f {RELAY_NAME} >/dev/null 2>&1; rm -rf {RELAY_DIR}; mkdir -m 700 {RELAY_DIR}")
    for filename, content in files.items():
        remote(f"umask 077 && cat > {RELAY_DIR}/{filename}", stdin=content)
    sealed = sealed_credential(credential)
    sql("DELETE FROM paperboat.selfhost_installations WHERE scope_id='usr_staging' AND capability='relay'")
    sql("UPDATE paperboat.control_tunnel_nodes SET state='draining',registry_expires_at=now() WHERE id LIKE 'stg_relay_%' AND id NOT LIKE 'stg_relay_install_%'")
    sql(f"INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,region,failure_domain,"
        f"roles,transports,capacity_observed_at,registry_expires_at,tls_spki_sha256) VALUES('{node}','{install}','1.0','initial_fixture','{host}',{RELAY_TCP_PORT},{RELAY_QUIC_PORT},"
        f"'registered','{REGION}','{REGION}',ARRAY['relay'],ARRAY['derp_quic','derp_wss'],now(),now()+interval '1 hour',decode('{pin}','hex'))")
    sql(f"INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) "
        f"VALUES('{install}','{node}',decode('{raw_pub.hex()}','hex'),decode('{hashlib.sha256(credential.encode()).hexdigest()}','hex'),decode('{sealed}','hex'),"
        f"'{RELAY_NAME}','relay','account','usr_staging','{install}',true)")
    sql(f"INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account','usr_staging','relay','self-hosted-only',ARRAY['{install}']) "
        "ON CONFLICT (scope_kind,scope_id,capability) DO UPDATE SET mode=excluded.mode, installation_ids=excluded.installation_ids")
    args = (f"-listen 0.0.0.0:{RELAY_QUIC_PORT} -wss-listen 0.0.0.0:{RELAY_TCP_PORT} -tls-cert /state/tls.crt -tls-key /state/tls.key -jwks /state/jwks.json "
            f"-issuer {api} -node-id {node} -node-generation 1 -control-url {api} -control-credential-file /state/runtime.credential -node-state /state/node-state.json")
    remote(f"docker run -d --name {RELAY_NAME} --restart unless-stopped --user 0:0 -v $PWD/{RELAY_DIR}:/state "
           f"-p {RELAY_TCP_PORT}:{RELAY_TCP_PORT} -p {RELAY_QUIC_PORT}:{RELAY_QUIC_PORT}/udp {image} {args}")
    return {"node": node, "installation": install}


def reset():
    revision = image_revision(existing_image())
    remote("docker compose stop server")
    keep = "/tmp/pb-staging-acme-cache.sql"
    remote(f"docker compose exec -T postgres pg_dump -U postgres -d paperboat_staging --data-only -t paperboat.control_server_node_acme_cache > {keep}", check=False)
    remote("docker compose exec -T postgres psql -U postgres -c 'DROP DATABASE IF EXISTS paperboat_staging WITH (FORCE)' -c 'CREATE DATABASE paperboat_staging'")
    create_hash_table()
    remote("docker compose run --rm migrate")
    remote(f"test -s {keep} && docker compose exec -T postgres psql -U postgres -d paperboat_staging -v ON_ERROR_STOP=1 < {keep}; rm -f {keep}", check=False)
    remote("docker compose up -d server")
    wait_ready()
    record_migration_hashes(revision)
    require_main_migrations(revision)
    seed()


COMMANDS = {"dns": (dns, 0), "grant": (grant, 0), "init": (init, 0), "build": (build, 1), "build-edge": (lambda commit: build(commit, "edge"), 1), "build-relay": (lambda commit: build(commit, "relay"), 1), "up": (up, 1), "seed": (seed, 0), "enroll": (enroll, 1), "reset": (reset, 0), "check": (lambda: require_main_migrations(image_revision(existing_image())), 0),
            "status": (lambda: print(json.dumps(status())), 0), "edge": (lambda image: print(json.dumps(edge(image))), 1), "edge-b": (lambda image: print(json.dumps(edge(image, True))), 1), "relay": (lambda image: print(json.dumps(relay(image))), 1), "down": (lambda: remote("docker compose down"), 0),
            "logs": (lambda: print(remote("docker compose logs --no-color --tail 80 server")), 0)}

if __name__ == "__main__":
    if len(sys.argv) < 2 or sys.argv[1] not in COMMANDS or len(sys.argv) - 2 != COMMANDS[sys.argv[1]][1]:
        sys.exit(__doc__)
    COMMANDS[sys.argv[1]][0](*sys.argv[2:])
