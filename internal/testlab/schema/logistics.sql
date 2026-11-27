CREATE TABLE warehouses (id BIGINT PRIMARY KEY,name VARCHAR(80) NOT NULL,country_code CHAR(2) NOT NULL,timezone VARCHAR(60) NOT NULL) COMMENT='Synthetic international warehouses'
-- statement
CREATE TABLE carriers (id BIGINT PRIMARY KEY,name VARCHAR(80) NOT NULL,service_level VARCHAR(20) NOT NULL) COMMENT='Carrier service level is separate from measured delivery performance'
-- statement
CREATE TABLE shipments (id BIGINT PRIMARY KEY,tracking_no VARCHAR(60) UNIQUE NOT NULL,external_order_no VARCHAR(60) NULL,warehouse_id BIGINT NOT NULL,carrier_id BIGINT NOT NULL,destination_country CHAR(2) NOT NULL,status VARCHAR(30) NOT NULL COMMENT 'in_transit,delivered,partial,lost,returned,cancelled',created_at DATETIME NOT NULL COMMENT 'UTC',promised_at DATETIME NOT NULL COMMENT 'UTC deadline; delivery exactly at deadline is on time',delivered_at DATETIME NULL COMMENT 'UTC; only completed full delivery has a value',weight_kg DECIMAL(10,3) NOT NULL,shipping_cost DECIMAL(12,2) NOT NULL COMMENT 'CNY',FOREIGN KEY(warehouse_id) REFERENCES warehouses(id),FOREIGN KEY(carrier_id) REFERENCES carriers(id),INDEX idx_ship_sla(promised_at,status)) COMMENT='Shipment headers; partial package delivery is not a completed shipment'
-- statement
CREATE TABLE packages (id BIGINT PRIMARY KEY,shipment_id BIGINT NOT NULL,package_no VARCHAR(60) UNIQUE NOT NULL,status VARCHAR(20) NOT NULL,weight_kg DECIMAL(10,3) NOT NULL,FOREIGN KEY(shipment_id) REFERENCES shipments(id)) COMMENT='Two packages per shipment, including mixed delivered/in-transit partial deliveries'
-- statement
CREATE TABLE tracking_events (id BIGINT PRIMARY KEY,event_key VARCHAR(70) NOT NULL COMMENT 'Repeated key is a duplicate scan',package_id BIGINT NOT NULL,event_type VARCHAR(30) NOT NULL,occurred_at DATETIME NOT NULL COMMENT 'UTC event time',received_at DATETIME NOT NULL COMMENT 'UTC ingress time; intentionally out of order',location_text VARCHAR(120) NULL,FOREIGN KEY(package_id) REFERENCES packages(id),INDEX idx_tracking_key(event_key)) COMMENT='Contains duplicate scans, missing locations and late arrivals'
-- statement
CREATE TABLE shipment_exceptions (id BIGINT PRIMARY KEY,shipment_id BIGINT NOT NULL,exception_type VARCHAR(30) NOT NULL,opened_at DATETIME NOT NULL,resolved_at DATETIME NULL,claim_amount DECIMAL(12,2) NULL COMMENT 'CNY; NULL means not assessed',FOREIGN KEY(shipment_id) REFERENCES shipments(id)) COMMENT='Multiple exceptions per shipment cause join fanout; open and resolved claims coexist'
-- statement
CREATE TABLE inventory_lots (id BIGINT PRIMARY KEY,warehouse_id BIGINT NOT NULL,sku VARCHAR(50) NOT NULL,initial_quantity INT NOT NULL,expires_on DATE NULL COMMENT 'NULL for non-perishable stock',FOREIGN KEY(warehouse_id) REFERENCES warehouses(id),UNIQUE(warehouse_id,sku)) COMMENT='Lot opening stock, with both expired and non-expiring products'
-- statement
CREATE TABLE inventory_transactions (id BIGINT PRIMARY KEY,lot_id BIGINT NOT NULL,quantity_delta INT NOT NULL COMMENT 'Signed stock change; opening quantity is on inventory_lots',transaction_type VARCHAR(30) NOT NULL,occurred_at DATETIME NOT NULL,shipment_id BIGINT NULL,FOREIGN KEY(lot_id) REFERENCES inventory_lots(id),FOREIGN KEY(shipment_id) REFERENCES shipments(id)) COMMENT='Physical stock ledger, not a snapshot; do not sum opening stock after a raw many-side join'
-- statement
CREATE VIEW v_warehouse_stock AS
SELECT l.id AS lot_id,l.warehouse_id,l.sku,l.expires_on,l.initial_quantity+COALESCE(t.quantity_delta,0) AS on_hand
FROM inventory_lots l LEFT JOIN (SELECT lot_id,SUM(quantity_delta) AS quantity_delta FROM inventory_transactions GROUP BY lot_id) t ON l.id=t.lot_id
