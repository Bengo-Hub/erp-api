-- Modify "approval_step_actions" table
ALTER TABLE "approval_step_actions" ADD COLUMN "metadata" jsonb NULL;
-- Modify "consultant_vouchers" table
ALTER TABLE "consultant_vouchers" ADD COLUMN "metadata" jsonb NULL;
