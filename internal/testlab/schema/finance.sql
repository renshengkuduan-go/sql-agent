CREATE TABLE counterparties (id BIGINT PRIMARY KEY,name VARCHAR(80) NOT NULL,country_code CHAR(2) NOT NULL,tax_id VARCHAR(40) NULL) COMMENT='Synthetic counterparties; duplicate names require ID-based joins'
-- statement
CREATE TABLE accounts (id BIGINT PRIMARY KEY,code VARCHAR(20) UNIQUE NOT NULL,name VARCHAR(80) NOT NULL,account_type VARCHAR(20) NOT NULL,currency CHAR(3) NOT NULL) COMMENT='Synthetic chart of accounts; balances retain their original currency'
-- statement
CREATE TABLE fx_rates (id BIGINT PRIMARY KEY,rate_date DATE NOT NULL,base_currency CHAR(3) NOT NULL,quote_currency CHAR(3) NOT NULL,rate DECIMAL(18,8) NOT NULL COMMENT '1 base_currency equals rate quote_currency',UNIQUE(rate_date,base_currency,quote_currency)) COMMENT='Daily synthetic FX to CNY; use matching business date, never current FX for historical totals'
-- statement
CREATE TABLE invoices (id BIGINT PRIMARY KEY,counterparty_id BIGINT NOT NULL,currency CHAR(3) NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'issued,void',issued_on DATE NOT NULL,due_on DATE NOT NULL,total_amount DECIMAL(14,2) NOT NULL,FOREIGN KEY(counterparty_id) REFERENCES counterparties(id)) COMMENT='Synthetic receivables; void invoices excluded from balance'
-- statement
CREATE TABLE invoice_lines (id BIGINT PRIMARY KEY,invoice_id BIGINT NOT NULL,description VARCHAR(120) NOT NULL,quantity INT NOT NULL,unit_price DECIMAL(12,2) NOT NULL,line_amount DECIMAL(14,2) NOT NULL,FOREIGN KEY(invoice_id) REFERENCES invoices(id)) COMMENT='Line amounts sum exactly to invoice header; decimal cents are significant'
-- statement
CREATE TABLE receipts (id BIGINT PRIMARY KEY,counterparty_id BIGINT NOT NULL,currency CHAR(3) NOT NULL,received_on DATE NOT NULL,status VARCHAR(20) NOT NULL,amount DECIMAL(14,2) NOT NULL,FOREIGN KEY(counterparty_id) REFERENCES counterparties(id)) COMMENT='Receipts may cover multiple invoices and leave unapplied credit'
-- statement
CREATE TABLE receipt_allocations (id BIGINT PRIMARY KEY,receipt_id BIGINT NOT NULL,invoice_id BIGINT NOT NULL,allocated_amount DECIMAL(14,2) NOT NULL,FOREIGN KEY(receipt_id) REFERENCES receipts(id),FOREIGN KEY(invoice_id) REFERENCES invoices(id),UNIQUE(receipt_id,invoice_id)) COMMENT='Many-to-many receipt/invoice bridge; allocation currency matches both headers'
-- statement
CREATE TABLE journal_entries (id BIGINT PRIMARY KEY,entry_date DATE NOT NULL,currency CHAR(3) NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'posted,draft',reversal_of_id BIGINT NULL,memo VARCHAR(120) NULL,FOREIGN KEY(reversal_of_id) REFERENCES journal_entries(id)) COMMENT='Double-entry journals, including linked reversals; drafts are not booked'
-- statement
CREATE TABLE journal_lines (id BIGINT PRIMARY KEY,entry_id BIGINT NOT NULL,account_id BIGINT NOT NULL,debit DECIMAL(14,2) NOT NULL,credit DECIMAL(14,2) NOT NULL,FOREIGN KEY(entry_id) REFERENCES journal_entries(id),FOREIGN KEY(account_id) REFERENCES accounts(id)) COMMENT='Each journal balances debit=credit; a line has either a debit or a credit'
-- statement
CREATE VIEW v_invoice_balances AS
SELECT i.id AS invoice_id,i.counterparty_id,i.currency,i.issued_on,i.due_on,i.total_amount,
 COALESCE(a.applied_amount,0) AS applied_amount,i.total_amount-COALESCE(a.applied_amount,0) AS outstanding_amount
FROM invoices i LEFT JOIN
 (SELECT a.invoice_id,SUM(a.allocated_amount) AS applied_amount FROM receipt_allocations a JOIN receipts r ON a.receipt_id=r.id WHERE r.status='settled' GROUP BY a.invoice_id) a ON i.id=a.invoice_id
WHERE i.status='issued'
