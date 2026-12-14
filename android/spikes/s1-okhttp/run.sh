#!/usr/bin/env bash
# Spike S1a runner (POSIX). Usage: ./run.sh <parity|headers|probe>
# Requires JDK 17+ on PATH. Never pass cookie values as args (env only).
set -euo pipefail
cd "$(dirname "$0")"
MODE="${1:-}"
if ! command -v java >/dev/null 2>&1; then
  echo "BLOCKED-compile-JDK: 'java' not on PATH. Install OpenJDK 17+ and retry."
  exit 2
fi
java -version 2>&1 | head -1
case "$MODE" in
  parity)  ./gradlew test --tests "spike.HeaderParityTest" --tests "spike.TikTokSupportTest" ;;
  headers) ./gradlew run --args="headers" ;;
  probe)
    if [ -z "${S1_COOKIE_FILE:-}" ]; then echo "BLOCKED-no-cookie-file-env: set S1_COOKIE_FILE"; exit 2; fi
    if [ -z "${S1_ROOM_IDS:-}" ]; then echo "BLOCKED-no-room-ids: set S1_ROOM_IDS"; exit 2; fi
    ./gradlew run --args="probe" ;;
  *) echo "usage: ./run.sh <parity|headers|probe>"; exit 2 ;;
esac
