CREATE TABLE borrowers (id BIGINT PRIMARY KEY,name VARCHAR(80) NOT NULL,segment VARCHAR(20) NOT NULL) COMMENT='Synthetic borrowers, not real persons; duplicate names do not identify a unique borrower'
-- statement
CREATE TABLE loans (id BIGINT PRIMARY KEY,borrower_id BIGINT NOT NULL,currency CHAR(3) NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'active,closed',principal_amount DECIMAL(14,2) NOT NULL,opened_on DATE NOT NULL,FOREIGN KEY(borrower_id) REFERENCES borrowers(id)) COMMENT='Synthetic fixed installment contracts; no actual credit score or prediction data'
-- statement
CREATE TABLE schedules (id BIGINT PRIMARY KEY,loan_id BIGINT NOT NULL,installment_no INT NOT NULL,due_on DATE NOT NULL,principal_due DECIMAL(14,2) NOT NULL,interest_due DECIMAL(14,2) NOT NULL,FOREIGN KEY(loan_id) REFERENCES loans(id),UNIQUE(loan_id,installment_no)) COMMENT='Four installments per loan; due_on equal to as-of date is not overdue'
-- statement
CREATE TABLE payments (id BIGINT PRIMARY KEY,loan_id BIGINT NOT NULL,currency CHAR(3) NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'settled,failed,reversed',amount DECIMAL(14,2) NOT NULL,paid_on DATE NOT NULL,FOREIGN KEY(loan_id) REFERENCES loans(id),INDEX(loan_id,status)) COMMENT='Repayment attempts; reversed and failed payments do not reduce outstanding balances'
-- statement
CREATE TABLE allocations (id BIGINT PRIMARY KEY,payment_id BIGINT NOT NULL,schedule_id BIGINT NOT NULL,principal_paid DECIMAL(14,2) NOT NULL,interest_paid DECIMAL(14,2) NOT NULL,FOREIGN KEY(payment_id) REFERENCES payments(id),FOREIGN KEY(schedule_id) REFERENCES schedules(id),UNIQUE(payment_id,schedule_id)) COMMENT='Repayment allocation bridge; sum of principal_paid+interest_paid equals its payment amount'
-- statement
CREATE TABLE daily_snapshots (id BIGINT PRIMARY KEY,loan_id BIGINT NOT NULL,snapshot_on DATE NOT NULL,principal_outstanding DECIMAL(14,2) NOT NULL,FOREIGN KEY(loan_id) REFERENCES loans(id),UNIQUE(loan_id,snapshot_on)) COMMENT='Authoritative synthetic historical balances; current repayment state cannot replace historical snapshots'
-- statement
CREATE VIEW v_schedule_balances AS
SELECT s.id AS schedule_id,s.loan_id,l.borrower_id,l.currency,l.status,s.due_on,s.principal_due,s.interest_due,COALESCE(a.principal_paid,0) AS principal_paid,COALESCE(a.interest_paid,0) AS interest_paid,s.principal_due-COALESCE(a.principal_paid,0) AS principal_outstanding,s.interest_due-COALESCE(a.interest_paid,0) AS interest_outstanding
FROM schedules s JOIN loans l ON s.loan_id=l.id LEFT JOIN (SELECT a.schedule_id,SUM(a.principal_paid) AS principal_paid,SUM(a.interest_paid) AS interest_paid FROM allocations a JOIN payments p ON a.payment_id=p.id WHERE p.status='settled' GROUP BY a.schedule_id) a ON s.id=a.schedule_id
-- statement
CREATE VIEW v_loan_balances AS
SELECT loan_id,borrower_id,currency,status,SUM(principal_outstanding) AS principal_outstanding,SUM(interest_outstanding) AS interest_outstanding FROM v_schedule_balances GROUP BY loan_id,borrower_id,currency,status
