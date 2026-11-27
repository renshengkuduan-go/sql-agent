CREATE TABLE suppliers (id BIGINT PRIMARY KEY,name VARCHAR(80) NOT NULL,country_code CHAR(2) NOT NULL) COMMENT='Synthetic procurement suppliers; names repeat and IDs distinguish them'
-- statement
CREATE TABLE products (id BIGINT PRIMARY KEY,sku VARCHAR(30) UNIQUE NOT NULL,name VARCHAR(80) NOT NULL) COMMENT='Procurement materials; names may repeat, SKU is unique'
-- statement
CREATE TABLE orders (id BIGINT PRIMARY KEY,supplier_id BIGINT NOT NULL,currency CHAR(3) NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'approved,cancelled',ordered_at DATETIME NOT NULL,due_on DATE NOT NULL,total_amount DECIMAL(14,2) NOT NULL,FOREIGN KEY(supplier_id) REFERENCES suppliers(id)) COMMENT='Purchase orders, not customer sales orders; all prices exclude tax'
-- statement
CREATE TABLE order_lines (id BIGINT PRIMARY KEY,order_id BIGINT NOT NULL,product_id BIGINT NOT NULL,quantity INT NOT NULL,unit_price DECIMAL(12,2) NOT NULL,FOREIGN KEY(order_id) REFERENCES orders(id),FOREIGN KEY(product_id) REFERENCES products(id),INDEX(order_id)) COMMENT='Each purchase order has two material lines; line value is quantity times unit_price'
-- statement
CREATE TABLE receipts (id BIGINT PRIMARY KEY,line_id BIGINT NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'posted,rejected',quantity_delta INT NOT NULL COMMENT 'positive receipts, negative posted returns, zero is an actual zero event',received_at DATETIME NOT NULL,FOREIGN KEY(line_id) REFERENCES order_lines(id),INDEX(line_id,status)) COMMENT='Split receipts and returns; only posted rows affect accepted quantity'
-- statement
CREATE TABLE invoices (id BIGINT PRIMARY KEY,order_id BIGINT NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'posted,void',amount DECIMAL(14,2) NOT NULL,issued_on DATE NOT NULL,FOREIGN KEY(order_id) REFERENCES orders(id),INDEX(order_id,status)) COMMENT='Supplier invoices can be split; only posted invoices count, values are order currency'
-- statement
CREATE VIEW v_receipt_balances AS
SELECT l.id AS line_id,l.order_id,l.product_id,l.quantity AS ordered_units,l.unit_price,COALESCE(r.accepted_units,0) AS accepted_units,l.quantity-COALESCE(r.accepted_units,0) AS open_units
FROM order_lines l LEFT JOIN (SELECT line_id,SUM(quantity_delta) AS accepted_units FROM receipts WHERE status='posted' GROUP BY line_id) r ON l.id=r.line_id
-- statement
CREATE VIEW v_order_reconciliation AS
SELECT o.id AS order_id,o.supplier_id,o.currency,o.status,o.ordered_at,o.due_on,o.total_amount,COALESCE(r.received_amount,0) AS received_amount,COALESCE(i.billed_amount,0) AS billed_amount,COALESCE(i.billed_amount,0)-COALESCE(r.received_amount,0) AS variance_amount
FROM orders o LEFT JOIN (SELECT order_id,SUM(accepted_units*unit_price) AS received_amount FROM v_receipt_balances GROUP BY order_id) r ON o.id=r.order_id
LEFT JOIN (SELECT order_id,SUM(amount) AS billed_amount FROM invoices WHERE status='posted' GROUP BY order_id) i ON o.id=i.order_id
