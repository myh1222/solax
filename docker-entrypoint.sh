#!/bin/sh
set -eu
umask 077

DB_PATH="${SOLAX_DB:-/data/server/solax.db}"
DB_DIR="$(dirname "$DB_PATH")"
TOKEN_FILE="$DB_DIR/client.token"

mkdir -p "$DB_DIR"

# The token file also marks completed bootstrap. Keep existing tokens intact.
if [ ! -f "$DB_PATH" ] || [ ! -s "$TOKEN_FILE" ]; then
  temporary="$(mktemp "$DB_DIR/.client.token.XXXXXX")"
  trap 'rm -f "$temporary"' EXIT
  solax server --db "$DB_PATH" init --recover --name local-cli > "$temporary"
  test -s "$temporary"
  mv -f "$temporary" "$TOKEN_FILE"
  trap - EXIT
fi

exec solax server --db "$DB_PATH" run --addr 0.0.0.0:8740
