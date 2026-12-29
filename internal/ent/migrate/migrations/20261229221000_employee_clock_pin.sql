-- Modify "employees" table: the PIN staff type on a clock-in station (hash, wrong tries, lock).
ALTER TABLE "employees" ADD COLUMN "clock_pin_hash" character varying NULL, ADD COLUMN "clock_pin_failures" bigint NOT NULL DEFAULT 0, ADD COLUMN "clock_pin_locked_until" timestamptz NULL;
