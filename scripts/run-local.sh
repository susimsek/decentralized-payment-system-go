#!/usr/bin/env bash
set -euo pipefail

project_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ ! -f "$project_dir/.env" ]]; then
  echo 'Missing .env. Copy .env.example and configure PostgreSQL and EVM RPC first.' >&2
  exit 1
fi

set -a
source "$project_dir/.env"
set +a
cd "$project_dir"
exec go run ./cmd/payment-api
