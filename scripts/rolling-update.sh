#!/usr/bin/env bash
# Updates the image of every service WITHOUT losing the chain, one island at a
# time (like a software upgrade on a live network): each recreated group starts
# from genesis and resyncs from whoever still has the history. The bridges
# between islands (made with docker network connect) are rebuilt along the way.
set -euo pipefail
cd "$(dirname "$0")/.."
step() { printf '\n\033[1;33m== %s ==\033[0m\n' "$*"; }

step "building the image"
docker compose build >/dev/null

step "side channel (beacon)"
docker compose up -d --no-deps beacon >/dev/null 2>&1

step "miners"
docker compose up -d --no-deps --force-recreate miner-a miner-b miner-c >/dev/null 2>&1

step "island B (syncs through the island A bridge that sits on net_b)"
docker compose up -d --no-deps --force-recreate b >/dev/null 2>&1
python3 scripts/snap.py wait-merged a b 180

step "island C (loses its bridge to net_a; reconnects)"
docker compose up -d --no-deps --force-recreate c >/dev/null 2>&1
./scripts/merge.sh c a

step "island A (syncs through the new C bridge; reconnects the bridge to net_b)"
docker compose up -d --no-deps --force-recreate a >/dev/null 2>&1
./scripts/merge.sh c a
./scripts/merge.sh a b

step "remaining services"
docker compose --profile late up -d --no-deps --force-recreate late monitor walletd >/dev/null 2>&1
until curl -sf localhost:18080/api/snapshot >/dev/null; do sleep 1; done
python3 scripts/snap.py wait-synced late 180
./scripts/status.sh
