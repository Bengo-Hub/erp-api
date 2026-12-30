-- Switch fringe benefit tax off on the loans and loan types that got it from the column default
UPDATE "employee_loans" SET "fringe_benefit" = false WHERE "fringe_benefit";
-- Modify "employee_loans" table
ALTER TABLE "employee_loans" ALTER COLUMN "fringe_benefit" SET DEFAULT false;
-- Switch it off on the loan types
UPDATE "loan_types" SET "fringe_benefit" = false WHERE "fringe_benefit";
-- Modify "loan_types" table
ALTER TABLE "loan_types" ALTER COLUMN "fringe_benefit" SET DEFAULT false;
