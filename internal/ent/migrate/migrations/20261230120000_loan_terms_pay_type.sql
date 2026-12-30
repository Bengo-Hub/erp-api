-- Modify "loan_types" table: the usual terms of a kind of loan.
ALTER TABLE "loan_types" ADD COLUMN "interest_rate" numeric(10,4) NOT NULL DEFAULT 0, ADD COLUMN "interest_method" character varying NOT NULL DEFAULT 'none', ADD COLUMN "interest_period" character varying NOT NULL DEFAULT 'year', ADD COLUMN "installments" bigint NOT NULL DEFAULT 0, ADD COLUMN "fringe_benefit" boolean NOT NULL DEFAULT true;
-- Modify "employee_loans" table: the terms a loan was issued with.
ALTER TABLE "employee_loans" ADD COLUMN "interest_period" character varying NOT NULL DEFAULT 'year', ADD COLUMN "total_interest" numeric(18,4) NOT NULL DEFAULT 0, ADD COLUMN "installments" bigint NOT NULL DEFAULT 0, ADD COLUMN "fringe_benefit" boolean NOT NULL DEFAULT true;
-- Modify "recovery_lines" table: the interest part of a recovered loan installment.
ALTER TABLE "recovery_lines" ADD COLUMN "interest" numeric(18,4) NOT NULL DEFAULT 0;
-- Modify "payslips" table: staff, casual or consultant pay.
ALTER TABLE "payslips" ADD COLUMN "pay_type" character varying NOT NULL DEFAULT 'staff';
