#!/usr/bin/env bash
# Atualiza a imagem de todos os serviços SEM perder a cadeia, uma ilha por vez
# (como um upgrade de software numa rede viva): cada grupo recriado começa do
# gênesis e ressincroniza com quem ainda tem a história. As pontes entre ilhas
# (feitas com docker network connect) são refeitas no caminho.
set -euo pipefail
cd "$(dirname "$0")/.."
step() { printf '\n\033[1;33m== %s ==\033[0m\n' "$*"; }

step "build da imagem"
docker compose build >/dev/null

step "canal secundário (beacon)"
docker compose up -d --no-deps beacon >/dev/null 2>&1

step "mineradores"
docker compose up -d --no-deps --force-recreate miner-a miner-b miner-c >/dev/null 2>&1

step "ilha B (sincroniza pela ponte da ilha A que está na net_b)"
docker compose up -d --no-deps --force-recreate b >/dev/null 2>&1
python3 scripts/snap.py wait-merged a b 180

step "ilha C (perde a ponte para a net_a; religa)"
docker compose up -d --no-deps --force-recreate c >/dev/null 2>&1
./scripts/merge.sh c a

step "ilha A (sincroniza pela nova ponte da C; religa a ponte para a net_b)"
docker compose up -d --no-deps --force-recreate a >/dev/null 2>&1
./scripts/merge.sh c a
./scripts/merge.sh a b

step "demais serviços"
docker compose --profile late up -d --no-deps --force-recreate late monitor walletd >/dev/null 2>&1
until curl -sf localhost:18080/api/snapshot >/dev/null; do sleep 1; done
python3 scripts/snap.py wait-synced late 180
./scripts/status.sh
