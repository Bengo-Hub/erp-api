-- Create "employee_exits" table: one row per employee leaving, from notice to the final pay.
CREATE TABLE "employee_exits" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "employee_id" uuid NOT NULL, "kind" character varying NOT NULL, "status" character varying NOT NULL DEFAULT 'open', "notice_date" timestamptz NULL, "last_working_day" timestamptz NOT NULL, "reason" text NULL, "final_pay" jsonb NULL, "final_payslip_id" uuid NULL, "interview" jsonb NULL, "cancel_reason" character varying NULL, "requested_by_employee" boolean NOT NULL DEFAULT false, "created_by" uuid NULL, "closed_at" timestamptz NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "employeeexit_one_open" to table: "employee_exits"
CREATE UNIQUE INDEX "employeeexit_one_open" ON "employee_exits" ("employee_id") WHERE ((status)::text = 'open'::text);
-- Create index "employeeexit_tenant_id_employee_id" to table: "employee_exits"
CREATE INDEX "employeeexit_tenant_id_employee_id" ON "employee_exits" ("tenant_id", "employee_id");
-- Create index "employeeexit_tenant_id_last_working_day" to table: "employee_exits"
CREATE INDEX "employeeexit_tenant_id_last_working_day" ON "employee_exits" ("tenant_id", "last_working_day");
-- Create index "employeeexit_tenant_id_status" to table: "employee_exits"
CREATE INDEX "employeeexit_tenant_id_status" ON "employee_exits" ("tenant_id", "status");
-- Create "exit_clearances" table: what each department signs off before the final pay.
CREATE TABLE "exit_clearances" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "exit_id" uuid NOT NULL, "area" character varying NOT NULL DEFAULT 'HR', "title" character varying NOT NULL, "position" bigint NOT NULL DEFAULT 0, "responsible_employee_id" uuid NULL, "status" character varying NOT NULL DEFAULT 'pending', "note" character varying NULL, "loss_damage_id" uuid NULL, "done_by" uuid NULL, "done_at" timestamptz NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "exitclearance_tenant_id_exit_id" to table: "exit_clearances"
CREATE INDEX "exitclearance_tenant_id_exit_id" ON "exit_clearances" ("tenant_id", "exit_id");
-- Create index "exitclearance_tenant_id_responsible_employee_id_status" to table: "exit_clearances"
CREATE INDEX "exitclearance_tenant_id_responsible_employee_id_status" ON "exit_clearances" ("tenant_id", "responsible_employee_id", "status");
-- Create "grievances" table
CREATE TABLE "grievances" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "reference" character varying NOT NULL, "raised_by" uuid NULL, "anonymous" boolean NOT NULL DEFAULT false, "category" character varying NOT NULL DEFAULT 'other', "subject" character varying NOT NULL, "details" text NULL, "about_employee_id" uuid NULL, "handler_employee_id" uuid NULL, "status" character varying NOT NULL DEFAULT 'new', "due_date" timestamptz NULL, "outcome" text NULL, "resolved_at" timestamptz NULL, "log" jsonb NULL, "disciplinary_id" uuid NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "grievance_tenant_id_handler_employee_id" to table: "grievances"
CREATE INDEX "grievance_tenant_id_handler_employee_id" ON "grievances" ("tenant_id", "handler_employee_id");
-- Create index "grievance_tenant_id_raised_by" to table: "grievances"
CREATE INDEX "grievance_tenant_id_raised_by" ON "grievances" ("tenant_id", "raised_by");
-- Create index "grievance_tenant_id_reference" to table: "grievances"
CREATE UNIQUE INDEX "grievance_tenant_id_reference" ON "grievances" ("tenant_id", "reference");
-- Create index "grievance_tenant_id_status_due_date" to table: "grievances"
CREATE INDEX "grievance_tenant_id_status_due_date" ON "grievances" ("tenant_id", "status", "due_date");
-- Create "headcount_positions" table: the posts a company plans to have in a year.
CREATE TABLE "headcount_positions" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "year" bigint NOT NULL, "department_id" uuid NULL, "job_title_id" uuid NOT NULL, "outlet_id" uuid NULL, "employment_type" character varying NULL, "planned" bigint NOT NULL DEFAULT 1, "monthly_cost" numeric(18,4) NOT NULL, "start_month" bigint NOT NULL DEFAULT 1, "status" character varying NOT NULL DEFAULT 'draft', "note" character varying NULL, "approved_by" uuid NULL, "approved_at" timestamptz NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "headcountposition_tenant_id_year" to table: "headcount_positions"
CREATE INDEX "headcountposition_tenant_id_year" ON "headcount_positions" ("tenant_id", "year");
-- Create index "headcountposition_tenant_id_year_job_title_id" to table: "headcount_positions"
CREATE INDEX "headcountposition_tenant_id_year_job_title_id" ON "headcount_positions" ("tenant_id", "year", "job_title_id");
-- Create "succession_plans" table: key jobs and who could take them over.
CREATE TABLE "succession_plans" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "job_title_id" uuid NOT NULL, "department_id" uuid NULL, "incumbent_id" uuid NULL, "risk" character varying NOT NULL DEFAULT 'medium', "impact" character varying NOT NULL DEFAULT 'medium', "candidates" jsonb NULL, "note" text NULL, "review_on" timestamptz NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "successionplan_tenant_id" to table: "succession_plans"
CREATE INDEX "successionplan_tenant_id" ON "succession_plans" ("tenant_id");
-- Create index "successionplan_tenant_id_incumbent_id" to table: "succession_plans"
CREATE INDEX "successionplan_tenant_id_incumbent_id" ON "succession_plans" ("tenant_id", "incumbent_id");
