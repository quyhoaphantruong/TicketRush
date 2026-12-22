-- One Postgres instance, one database per service: each service owns its own schema
-- and never reads another service's tables.
--
-- Safe to run any number of times: it only creates the databases that are missing.
-- It runs twice over:
--   * by the postgres image, when the volume is first created (docker-entrypoint-initdb.d);
--   * by the postgres-databases job in docker-compose.yml, on every `docker compose up`,
--     so a database added here also reaches an existing volume.
--
-- To add a service: add a line below. (CREATE DATABASE has no IF NOT EXISTS, so each line
-- builds the statement only when the database is missing, and psql's \gexec runs it.)

SELECT 'CREATE DATABASE inventory'    WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'inventory')    \gexec
SELECT 'CREATE DATABASE catalog'      WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'catalog')      \gexec
SELECT 'CREATE DATABASE booking'      WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'booking')      \gexec
SELECT 'CREATE DATABASE payment'      WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'payment')      \gexec
SELECT 'CREATE DATABASE notification' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'notification') \gexec
SELECT 'CREATE DATABASE users'        WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'users')        \gexec
