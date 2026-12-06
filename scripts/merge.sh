#!/usr/bin/env bash
# Une a ilha X à rede da ilha Y criando K pontes: K nós de X (sorteados) passam
# a estar também na rede de Y (com o alias "seed" de lá). Com várias pontes,
# a queda de um nó não parte a rede de novo. O resto acontece sozinho: os nós
# de Y reconsultam o DNS seed, acham as pontes, comparam trabalho e reorganizam.
#   uso: ./scripts/merge.sh a b [K=2]
set -euo pipefail
cd "$(dirname "$0")/.."
from=${1:?uso: merge.sh <ilha-origem> <ilha-destino> [pontes]}; to=${2:?}; k=${3:-${BRIDGES:-2}}
already=0
for c in $(docker compose ps -q "$from"); do
  docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' "$c" | grep -q "minibtc_net_$to" && already=$((already + 1))
done
for c in $(docker compose ps -q "$from" | shuf); do
  [ "$already" -ge "$k" ] && break
  if ! docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' "$c" | grep -q "minibtc_net_$to"; then
    docker network connect --alias seed "minibtc_net_$to" "$c"
    echo "== ponte: $(docker inspect -f '{{.Name}}' "$c" | sed 's#^/minibtc-##') agora também em net_$to =="
    already=$((already + 1))
  fi
done
python3 scripts/snap.py wait-merged "$from" "$to" 120
