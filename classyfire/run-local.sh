#!/usr/bin/env bash
# Run the ClassyFire sidecar locally on 127.0.0.1:8000, where `go run ./server` finds it

set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VENV="$DIR/.venv"
PYTHON="${PYTHON:-python3}"

shopt -s nullglob
wheels=("$DIR"/wheel/classyfire-*.whl)
if [ "${#wheels[@]}" -ne 1 ]; then
  echo "expected exactly one classyfire wheel in $DIR/wheel, found ${#wheels[@]}" >&2
  exit 1
fi
wheel="${wheels[0]}"

if [ ! -x "$VENV/bin/python" ]; then
  echo "creating $VENV"
  "$PYTHON" -m venv "$VENV"
fi
if [ "$(cat "$VENV/.installed-wheel" 2>/dev/null)" != "$(basename "$wheel")" ]; then
  echo "installing $(basename "$wheel")"
  "$VENV/bin/pip" install --quiet --upgrade pip
  "$VENV/bin/pip" install --quiet --force-reinstall "$wheel"
  basename "$wheel" > "$VENV/.installed-wheel"
fi

exec "$VENV/bin/python" "$DIR/server.py"
