#!/usr/bin/env bash
# Setup for the intro demo (demo.tape): the fake Cloudflare API filled with
# the intro scenario (cf-infra-demo/scenario.go), and its manifests
# (intro/), one file per app as in a real account. The account drifted from
# them in a few places, and they add a bucket and a custom domain, so apply
# has a mix of changes to show.
set -euo pipefail

cp /data/.cf-infra-demo /usr/local/bin/cf-infra-demo
ln -sf cf-infra-demo /usr/local/bin/cf-infra

# Each request waits about this long, so that progress can be watched
cf-infra-demo serve -scenario intro -delay "${DEMO_DELAY:-0.3}" >/tmp/fake.log 2>&1 &
for _ in $(seq 50); do
  (echo >/dev/tcp/127.0.0.1/8787) 2>/dev/null && break
  sleep 0.1
done

work=/tmp/demo/cloudflare-config
mkdir -p "$work"
cp -R /data/intro/. "$work"
cd "$work"
