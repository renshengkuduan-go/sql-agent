CREATE TABLE customers (
 id BIGINT PRIMARY KEY, tenant_id INT NOT NULL, display_name VARCHAR(80) NOT NULL,
 email VARCHAR(160) NULL, country_code CHAR(2) NOT NULL,
 registered_at DATETIME NOT NULL COMMENT 'UTC registration time', deleted_at DATETIME NULL COMMENT 'Non-null means soft deleted',
 INDEX idx_customer_tenant(tenant_id,registered_at)
) COMMENT='Synthetic customers; names are not unique, email may be NULL, include guests and soft deletes'
-- statement
CREATE TABLE categories (id BIGINT PRIMARY KEY,parent_id BIGINT NULL,name VARCHAR(80) NOT NULL,FOREIGN KEY(parent_id) REFERENCES categories(id)) COMMENT='Synthetic category hierarchy, at most two levels'
-- statement
CREATE TABLE products (id BIGINT PRIMARY KEY,category_id BIGINT NOT NULL,sku VARCHAR(40) UNIQUE NOT NULL,name VARCHAR(80) NOT NULL,list_price DECIMAL(12,2) NOT NULL COMMENT 'CNY catalog price; orders carry their own currency',discontinued TINYINT NOT NULL,FOREIGN KEY(category_id) REFERENCES categories(id)) COMMENT='Synthetic product variants can have the same name'
-- statement
CREATE TABLE orders (
 id BIGINT PRIMARY KEY,tenant_id INT NOT NULL,customer_id BIGINT NULL COMMENT 'NULL means guest checkout',currency CHAR(3) NOT NULL,
 status VARCHAR(30) NOT NULL COMMENT 'pending,paid,cancelled,partially_refunded,refunded',ordered_at DATETIME NOT NULL COMMENT 'UTC',paid_at DATETIME NULL COMMENT 'UTC, NULL for unpaid',
 gross_amount DECIMAL(14,2) NOT NULL COMMENT 'Sum of item quantity times unit price',discount_amount DECIMAL(14,2) NOT NULL,shipping_amount DECIMAL(14,2) NOT NULL,total_amount DECIMAL(14,2) NOT NULL COMMENT 'gross-discount+shipping, in order currency',
 FOREIGN KEY(customer_id) REFERENCES customers(id),INDEX idx_orders_time(ordered_at),INDEX idx_orders_tenant(tenant_id,status)
) COMMENT='Synthetic order headers; never sum different currencies together; tenant_id is a query attribute, not enforced row security'
-- statement
CREATE TABLE order_items (id BIGINT PRIMARY KEY,order_id BIGINT NOT NULL,product_id BIGINT NOT NULL,quantity INT NOT NULL,unit_price DECIMAL(12,2) NOT NULL COMMENT 'Order currency',discount_amount DECIMAL(12,2) NOT NULL,net_amount DECIMAL(14,2) NOT NULL COMMENT 'quantity*unit_price-discount',FOREIGN KEY(order_id) REFERENCES orders(id),FOREIGN KEY(product_id) REFERENCES products(id),INDEX idx_items_order(order_id)) COMMENT='Three rows per order; joining items to payments directly multiplies totals'
-- statement
CREATE TABLE payments (id BIGINT PRIMARY KEY,order_id BIGINT NOT NULL,attempt_key VARCHAR(64) UNIQUE NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'succeeded,failed,pending',amount DECIMAL(14,2) NOT NULL COMMENT 'Order currency; failed attempts are not revenue',paid_at DATETIME NULL,FOREIGN KEY(order_id) REFERENCES orders(id),INDEX idx_payment_order(order_id,status)) COMMENT='Multiple payment attempts and split successful payments create one-to-many join fanout'
-- statement
CREATE TABLE refunds (id BIGINT PRIMARY KEY,order_id BIGINT NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'succeeded,pending',amount DECIMAL(14,2) NOT NULL COMMENT 'Positive refund amount in order currency',requested_at DATETIME NOT NULL,settled_at DATETIME NULL,reason VARCHAR(80) NULL,FOREIGN KEY(order_id) REFERENCES orders(id)) COMMENT='Partial/full refunds; pending refunds do not reduce settled net cash'
-- statement
CREATE TABLE inventory_movements (id BIGINT PRIMARY KEY,product_id BIGINT NOT NULL,warehouse_code VARCHAR(20) NOT NULL,quantity_delta INT NOT NULL COMMENT 'Signed units, receipt positive and sale negative',reason VARCHAR(30) NOT NULL,occurred_at DATETIME NOT NULL,FOREIGN KEY(product_id) REFERENCES products(id)) COMMENT='Synthetic inventory ledger; sum signed movements per SKU and warehouse'
-- statement
CREATE VIEW v_order_financials AS
SELECT o.id AS order_id,o.tenant_id,o.customer_id,o.currency,o.status,o.ordered_at,o.total_amount,
 COALESCE(p.paid_amount,0) AS paid_amount,COALESCE(r.refund_amount,0) AS refund_amount,
 COALESCE(p.paid_amount,0)-COALESCE(r.refund_amount,0) AS net_cash
FROM orders o
LEFT JOIN (SELECT order_id,SUM(amount) AS paid_amount FROM payments WHERE status='succeeded' GROUP BY order_id) p ON o.id=p.order_id
LEFT JOIN (SELECT order_id,SUM(amount) AS refund_amount FROM refunds WHERE status='succeeded' GROUP BY order_id) r ON o.id=r.order_id
