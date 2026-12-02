# The browser canary controller (tools/probe/browser_canary.py, every 5 minutes) in the Playwright image its jobs need: no docker socket,
# its Chromium and WebKit jobs run as children with the pinned edge addresses in the job (BROWSER_CANARY_LOCAL). Build context: the repository root (canary.py reaches deploy/health_report.py two directories up).
# The Playwright version must equal browser_canary.py IMAGE.
FROM mcr.microsoft.com/playwright:v1.65.1-noble
RUN apt-get update && apt-get install -y --no-install-recommends libnss-wrapper openssh-client \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir /pw && cd /pw && npm install --no-audit --no-fund --omit=dev playwright-core@1.65.1
WORKDIR /opt/probe
COPY tools/probe/canary.py tools/probe/browser_canary.py tools/probe/browser_canary.mjs ./tools/probe/
COPY deploy/health_report.py ./deploy/
COPY tools/probe/anvit/run-every.sh ./
RUN useradd -u 10001 -M -d /tmp -s /usr/sbin/nologin probe
USER 10001:10001
ENV HOME=/tmp BROWSER_CANARY_PW=/pw PW_MODULE=/pw/node_modules/playwright-core/index.mjs BROWSER_CANARY_LOCAL=1 CANARY_STATE=/state BROWSER_CANARY_SECRETS=/secret
ENTRYPOINT ["/opt/probe/run-every.sh", "300", "python3", "/opt/probe/tools/probe/browser_canary.py"]
