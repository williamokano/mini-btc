#!/usr/bin/env bash
# Lists the bridge nodes (attached to more than one island network).
cd "$(dirname "$0")/.."
for c in $(docker compose ps -q a b c late 2>/dev/null); do
  nets=$(docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' "$c" | sed 's/minibtc_//g')
  [ "$(echo $nets | wc -w)" -gt 1 ] && echo "$(docker inspect -f '{{.Name}}' "$c" | sed 's#^/minibtc-##'): $nets"
done
exit 0
