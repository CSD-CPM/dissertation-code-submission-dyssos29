-- Run against payment_service_db ONLY, as a PostgreSQL administrator.
-- River's own migrations create tables. This script only provisions its schema.
CREATE SCHEMA IF NOT EXISTS river AUTHORIZATION payment_service_user;
