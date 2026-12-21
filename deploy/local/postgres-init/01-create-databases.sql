-- Runs once, when the postgres volume is first created (docker-entrypoint-initdb.d).
-- One Postgres instance, one database per service: each service owns its own schema
-- and never reads another service's tables.
--
-- To add a service later (payment, ...), add a line here, e.g.
--   CREATE DATABASE payment;
-- then recreate the volume (docker compose down -v) or run the statement by hand:
--   docker compose exec postgres psql -U ticketrush -d postgres -c 'CREATE DATABASE payment'

CREATE DATABASE inventory;
CREATE DATABASE catalog;
CREATE DATABASE booking;
CREATE DATABASE payment;
CREATE DATABASE notification;
