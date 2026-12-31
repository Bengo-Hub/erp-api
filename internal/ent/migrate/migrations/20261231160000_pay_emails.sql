-- Create "pay_emails" table: every e-mail about pay, waiting, sent or refused
CREATE TABLE "pay_emails" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "kind" character varying NOT NULL, "object_id" uuid NOT NULL, "employee_id" uuid NULL, "period" timestamptz NOT NULL, "recipient_name" character varying NULL, "email" character varying NULL, "subject" character varying NULL, "message" text NULL, "status" character varying NOT NULL DEFAULT 'scheduled', "reason" character varying NULL, "trigger" character varying NOT NULL DEFAULT 'manual', "scheduled_at" timestamptz NOT NULL, "sent_at" timestamptz NULL, "attempts" bigint NOT NULL DEFAULT 0, "created_by" uuid NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "payemail_status_scheduled_at" to table: "pay_emails"
CREATE INDEX "payemail_status_scheduled_at" ON "pay_emails" ("status", "scheduled_at");
-- Create index "payemail_tenant_id_kind_object_id" to table: "pay_emails"
CREATE INDEX "payemail_tenant_id_kind_object_id" ON "pay_emails" ("tenant_id", "kind", "object_id");
-- Create index "payemail_tenant_id_period" to table: "pay_emails"
CREATE INDEX "payemail_tenant_id_period" ON "pay_emails" ("tenant_id", "period");
-- Modify "payslips" table
ALTER TABLE "payslips" ADD COLUMN "number" character varying NULL;
-- Modify "casual_payments" table
ALTER TABLE "casual_payments" ADD COLUMN "metadata" jsonb NULL;
