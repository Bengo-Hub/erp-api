-- Create "document_shares" table: link-only public shares of contracts, employee documents and
-- document templates. Only the SHA-256 of each token is stored.
CREATE TABLE "document_shares" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "target_type" character varying NOT NULL, "target_id" character varying NOT NULL, "employee_id" uuid NULL, "params" jsonb NULL, "token_hash" character varying NOT NULL, "allowed_formats" jsonb NULL, "expires_at" timestamptz NULL, "revoked_at" timestamptz NULL, "created_by" uuid NULL, "access_count" bigint NOT NULL DEFAULT 0, "last_accessed_at" timestamptz NULL, "created_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "documentshare_token_hash" to table: "document_shares"
CREATE UNIQUE INDEX "documentshare_token_hash" ON "document_shares" ("token_hash");
-- Create index "documentshare_tenant_id_target_type_target_id" to table: "document_shares"
CREATE INDEX "documentshare_tenant_id_target_type_target_id" ON "document_shares" ("tenant_id", "target_type", "target_id");
-- Modify "company_settings" table: the officer pay policy moved to the inherited AppSetting
-- "officer_remuneration". cmd/migrate drops the column itself (the online diff never drops columns).
ALTER TABLE "company_settings" DROP COLUMN "officer_remuneration_policy";
