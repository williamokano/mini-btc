#!/usr/bin/env bash
# Parte a rede de novo (desfaz o merge) para repetir o experimento.
set -euo pipefail
cd "$(dirname "$0")/.."
docker network disconnect minibtc_net_b "$(docker compose ps -q n2)" && echo "n2 desconectado da net_b: ilhas isoladas novamente"
