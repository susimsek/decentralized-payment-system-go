#!/usr/bin/env bash
set -euo pipefail

if [[ -z "${DATABASE_URL:-}" ]]; then
  echo 'DATABASE_URL must be set before applying migrations.' >&2
  exit 1
fi

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f "$script_dir/../infra/postgres/migrations/001_create_payments.sql"
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f "$script_dir/../infra/postgres/migrations/002_idempotency.sql"
