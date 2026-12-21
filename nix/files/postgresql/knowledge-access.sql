-- Run as the operator in the Knowledge database.
BEGIN;
SET LOCAL search_path = pg_catalog;
DO $check$
BEGIN
    IF current_database() <> 'loom_knowledge' THEN
        RAISE EXCEPTION 'Connect to loom_knowledge for Knowledge setup';
    END IF;
    IF NOT EXISTS (SELECT FROM pg_database WHERE datname=current_database() AND datdba=current_user::regrole) THEN
        RAISE EXCEPTION 'The cluster operator must own the Knowledge database';
    END IF;
    IF EXISTS (SELECT FROM pg_auth_members WHERE member = 'loom_knowledge'::regrole) THEN
        RAISE EXCEPTION 'The dedicated Knowledge role must have no other role memberships';
    END IF;
END
$check$;
ALTER ROLE loom_knowledge LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD NULL;
REVOKE ALL ON DATABASE loom_knowledge FROM PUBLIC, loom_knowledge;
GRANT CONNECT, TEMPORARY ON DATABASE loom_knowledge TO loom_knowledge;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
CREATE SCHEMA IF NOT EXISTS personal AUTHORIZATION loom_knowledge;
CREATE SCHEMA IF NOT EXISTS company AUTHORIZATION loom_knowledge;
CREATE SCHEMA IF NOT EXISTS shared AUTHORIZATION loom_knowledge;
COMMIT;
