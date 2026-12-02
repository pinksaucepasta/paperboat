# The status page probe of one vantage point (tools/probe/status_run.py, every minute): http/tuf/net checks plus the canary steps it
# drives on its host's canary machine over ssh. Build context: the repository root. See compose.yaml for how it runs.
FROM ubuntu:24.04
RUN apt-get update && apt-get install -y --no-install-recommends python3 curl openssl openssh-client ca-certificates \
 && rm -rf /var/lib/apt/lists/*
WORKDIR /opt/probe
COPY tools/probe/canary.py tools/probe/status_report.py tools/probe/status_run.py tools/probe/probe.sh tools/probe/probe_http.py tools/probe/probe_ws.py tools/probe/ws_origin.py tools/probe/console_reads.py tools/probe/anvit/run-every.sh ./
# canary.py looks for the admin-panel report module at <its dir>/../../deploy
COPY deploy/health_report.py /deploy/health_report.py
# uid 1000 (the base image's `ubuntu`) is the pbt user of the canary machine: its relay file directory is mode 0700 for that uid only
USER 1000:1000
ENV HOME=/tmp
ENTRYPOINT ["/opt/probe/run-every.sh", "60", "python3", "/opt/probe/status_run.py"]
