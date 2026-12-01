#!/bin/sh
set -eu
pid=${1:?usage: measure-memory.sh PID SECONDS PHASE}
duration=${2:-60}
phase=${3:-load}
case "$pid:$duration" in *[!0-9:]*) exit 2;; esac
[ "$duration" -gt 0 ] || exit 2
[ -r "/proc/$pid/status" ] || exit 2
case "$phase" in idle|load|recovery) ;; *) exit 2;; esac
start=$(date +%s)
printf 'phase,seconds,rss_kib,hwm_kib,pss_kib,system_available_kib\n'
while [ -r "/proc/$pid/status" ]; do
  elapsed=$(($(date +%s)-start))
  [ "$elapsed" -lt "$duration" ] || exit 0
  set -- $(awk '/^VmRSS:/ {r=$2} /^VmHWM:/ {h=$2} END {print r+0,h+0}' "/proc/$pid/status")
  pss=NA
  if [ -r "/proc/$pid/smaps_rollup" ]; then
    pss=$(awk '/^Pss:/ {print $2; exit}' "/proc/$pid/smaps_rollup") || pss=NA
  elif [ -r "/proc/$pid/smaps" ]; then
    pss=$(awk '/^Pss:/ {s+=$2} END {print s+0}' "/proc/$pid/smaps") || pss=NA
  fi
  available=$(awk '/^MemAvailable:/ {print $2; found=1} END {if(!found) print "NA"}' /proc/meminfo)
  printf '%s,%s,%s,%s,%s,%s\n' "$phase" "$elapsed" "$1" "$2" "${pss:-NA}" "$available"
  sleep 1
done
echo "process exited during memory measurement" >&2
exit 1
