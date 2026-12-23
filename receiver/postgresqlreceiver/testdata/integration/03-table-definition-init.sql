CREATE USER otelu WITH PASSWORD 'otelp';
GRANT pg_monitor TO otelu;
-- No grants on the tables below: their definitions must be readable from the catalog alone.

-- A mixed-case owner, which must be reported as AppOwner, not "AppOwner".
CREATE ROLE "AppOwner";
-- A database with no tables is still reported, by its db.server.database_definition event.
CREATE DATABASE empty_db;

CREATE TABLE public.accounts (
    id serial PRIMARY KEY,
    email text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX accounts_email_idx ON public.accounts (email) WHERE email IS NOT NULL;
-- A descending key and an INCLUDE column, reported in key_columns and included_columns.
CREATE INDEX accounts_created_idx ON public.accounts (created_at DESC) INCLUDE (email);

CREATE SCHEMA sales AUTHORIZATION "AppOwner";
CREATE TABLE sales.orders (
    id bigint NOT NULL,
    account_id integer NOT NULL REFERENCES public.accounts (id),
    created_at date NOT NULL
) PARTITION BY RANGE (created_at);
CREATE TABLE sales.orders_2025 PARTITION OF sales.orders FOR VALUES FROM ('2025-01-01') TO ('2026-01-01');
CREATE TABLE sales.orders_2026 PARTITION OF sales.orders FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
ALTER TABLE sales.orders OWNER TO "AppOwner";

-- Views are not tables and must not be reported.
CREATE VIEW public.account_emails AS SELECT email FROM public.accounts;
