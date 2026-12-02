-- Modify "company_settings" table
ALTER TABLE "company_settings" ADD COLUMN "officer_remuneration_policy" character varying NOT NULL DEFAULT 'flexible';
