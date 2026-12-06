#!/usr/bin/env bash
# Estado da rede inteira, via monitor.
exec python3 "$(dirname "$0")/snap.py" status
