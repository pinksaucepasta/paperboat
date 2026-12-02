#!/bin/sh
# lego's exec DNS provider for the S3 fixture certificate: present|cleanup FQDN VALUE (s3_fixture.dns_hook).
cd "$S3FIX_REPO" && exec "$S3FIX_PYTHON" -m e2e.fixtures.s3_fixture dns "$@"
