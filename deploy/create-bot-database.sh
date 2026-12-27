#!/bin/sh
# Виконується один раз, коли база щойно створена: бот отримує власну базу й не бачить чужих таблиць.
set -eu
psql -v ON_ERROR_STOP=1 -v password="$BOT_DB_PASSWORD" --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" <<'SQL'
CREATE ROLE bot LOGIN PASSWORD :'password';
CREATE DATABASE bot OWNER bot;
REVOKE CONNECT ON DATABASE auditor FROM PUBLIC;
REVOKE CONNECT ON DATABASE bot FROM PUBLIC;
SQL
