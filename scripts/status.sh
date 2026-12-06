#!/usr/bin/env bash
# State of the whole network, via the monitor.
exec python3 "$(dirname "$0")/snap.py" status
