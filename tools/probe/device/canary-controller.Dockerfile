# The probe device's access canary and status page probe in one container (tools/probe/canary.py every 2 minutes, status_run.py every minute):
# the user-path steps between its two canary machines, the status checks of every region, alerts. Build context: the repository root. See compose.yaml.
FROM ubuntu:24.04
RUN apt-get update && apt-get install -y --no-install-recommends python3 curl openssl openssh-client ca-certificates \
 && rm -rf /var/lib/apt/lists/*
WORKDIR /opt/probe
COPY tools/probe/canary.py tools/probe/status_report.py tools/probe/status_run.py tools/probe/probe.sh tools/probe/probe_http.py tools/probe/probe_ws.py tools/probe/ws_origin.py tools/probe/console_reads.py tools/probe/device/run-every.sh tools/probe/device/with-edges.sh ./
# canary.py looks for the admin-panel report module at <its dir>/../../deploy
COPY deploy/health_report.py /deploy/health_report.py
# uid 1000 (the base image's `ubuntu`) is the pbt user of the canary machine; the host's config and key files are mode 0400 for that uid
USER 1000:1000
ENV HOME=/tmp
# two loops: the access canary (every 2 minutes: a run with the WebSocket holds takes ~100 s) and the status post every minute, which carries the newest run's steps
ENTRYPOINT ["/bin/sh", "-c", "/opt/probe/run-every.sh 120 /opt/probe/with-edges.sh python3 /opt/probe/canary.py & exec /opt/probe/run-every.sh 60 python3 /opt/probe/status_run.py"]
