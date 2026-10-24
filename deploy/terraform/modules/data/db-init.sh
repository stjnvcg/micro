#!/bin/sh
# Creates one login role and one database per service on the shared RDS instance, so that
# the order service cannot read inventory data and the other way round (database-per-service).
#
# Runs as a one-off ECS task inside the VPC, because the database has no public address. It
# is idempotent: every run leaves the same result, and it also rotates a role's password to
# whatever the secret currently holds.
#
# Environment: PGHOST PGUSER PGPASSWORD PGDATABASE (the master user), PGSSLMODE,
#              ORDERS_DB_PASSWORD INVENTORY_DB_PASSWORD
set -eu

: "${ORDERS_DB_PASSWORD:?}" "${INVENTORY_DB_PASSWORD:?}"

# The quoted heredoc stops the shell from touching the SQL; the passwords go in as psql variables
# (:'name' quotes them as literals), never through shell expansion.
psql --no-psqlrc -v ON_ERROR_STOP=1 \
  -v orders_pw="$ORDERS_DB_PASSWORD" -v inventory_pw="$INVENTORY_DB_PASSWORD" <<'SQL'
SELECT format('CREATE ROLE %I LOGIN', r)
FROM (VALUES ('orders_svc'), ('inventory_svc')) AS t(r)
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = r) \gexec

SELECT format('ALTER ROLE orders_svc PASSWORD %L', :'orders_pw') \gexec
SELECT format('ALTER ROLE inventory_svc PASSWORD %L', :'inventory_pw') \gexec

-- The master user is no superuser on RDS: it must be a member of a role to create a database owned by it.
GRANT orders_svc TO CURRENT_USER;
GRANT inventory_svc TO CURRENT_USER;

SELECT format('CREATE DATABASE %I OWNER %I', d, o)
FROM (VALUES ('orders', 'orders_svc'), ('inventory', 'inventory_svc')) AS t(d, o)
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = d) \gexec

-- Nobody else may even connect: PostgreSQL lets every role connect to every database by default.
REVOKE CONNECT ON DATABASE orders FROM PUBLIC;
REVOKE CONNECT ON DATABASE inventory FROM PUBLIC;
SQL

echo "databases ready: orders (orders_svc), inventory (inventory_svc)"
