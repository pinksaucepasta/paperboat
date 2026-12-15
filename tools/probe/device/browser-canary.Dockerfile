# The browser canary controller (tools/probe/browser_canary.py, every 5 minutes) and the hourly account probe (tools/probe/account.py) in the Playwright image their jobs need: no docker socket,
# its headless Chromium jobs run as children with the pinned edge addresses in the job (BROWSER_CANARY_LOCAL). Build context: the repository root (canary.py reaches deploy/health_report.py two directories up).
# The Playwright version must equal browser_canary.py IMAGE.
FROM mcr.microsoft.com/playwright:v1.65.1-noble
RUN apt-get update && apt-get install -y --no-install-recommends openssh-client \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir /pw && cd /pw && npm install --no-audit --no-fund --omit=dev playwright-core@1.65.1
WORKDIR /opt/probe
COPY tools/probe/canary.py tools/probe/status_report.py tools/probe/browser_canary.py tools/probe/browser_canary.mjs tools/probe/account.py tools/probe/console_signout.mjs tools/probe/console_machines.mjs tools/probe/sweep_daemons.py ./tools/probe/
COPY tools/device-smoke/console_session.mjs tools/device-smoke/mint_enrollment_token.mjs tools/device-smoke/approve_cli_login.mjs ./tools/device-smoke/
COPY deploy/health_report.py ./deploy/
COPY tools/probe/device/run-every.sh tools/probe/device/with-edges.sh tools/probe/device/account-run.sh ./
USER 1000:1000
ENV HOME=/tmp BROWSER_CANARY_PW=/pw PW_MODULE=/pw/node_modules/playwright-core/index.mjs BROWSER_CANARY_LOCAL=1 CANARY_STATE=/state BROWSER_CANARY_SECRETS=/secret
ENTRYPOINT ["/opt/probe/run-every.sh", "300", "/opt/probe/with-edges.sh", "python3", "/opt/probe/tools/probe/browser_canary.py"]
