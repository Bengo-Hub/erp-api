-- Create "tax_cards" table: months of a P9 card from before the payroll was in the ERP, and whether the return is filed
CREATE TABLE "tax_cards" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "employee_id" uuid NOT NULL, "year" bigint NOT NULL, "earlier" jsonb NULL, "filed_at" timestamptz NULL, "reminded_days" bigint NULL, "updated_by" uuid NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "taxcard_tenant_id_employee_id_year" to table: "tax_cards"
CREATE UNIQUE INDEX "taxcard_tenant_id_employee_id_year" ON "tax_cards" ("tenant_id", "employee_id", "year");
-- Create index "taxcard_tenant_id_year" to table: "tax_cards"
CREATE INDEX "taxcard_tenant_id_year" ON "tax_cards" ("tenant_id", "year");
