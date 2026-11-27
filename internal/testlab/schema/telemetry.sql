CREATE TABLE sites (id BIGINT PRIMARY KEY,name VARCHAR(80) NOT NULL,timezone VARCHAR(50) NOT NULL,currency CHAR(3) NOT NULL) COMMENT='Synthetic metering sites; UTC timestamps and local reporting dates have different meanings'
-- statement
CREATE TABLE devices (id BIGINT PRIMARY KEY,site_id BIGINT NOT NULL,name VARCHAR(80) NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'active,retired',FOREIGN KEY(site_id) REFERENCES sites(id)) COMMENT='Synthetic electricity meters; display names repeat across sites'
-- statement
CREATE TABLE readings (id BIGINT PRIMARY KEY,event_key VARCHAR(50) NOT NULL,device_id BIGINT NOT NULL,occurred_at DATETIME NOT NULL,received_at DATETIME NOT NULL,quality VARCHAR(20) NOT NULL COMMENT 'valid,invalid',unit VARCHAR(12) NULL COMMENT 'Wh,kWh or unknown NULL',reading_value DECIMAL(14,3) NULL,FOREIGN KEY(device_id) REFERENCES devices(id),INDEX(event_key,id),INDEX(occurred_at)) COMMENT='Raw repeated event deliveries; BIGINT ids exceed JavaScript safe integer range, NULL differs from numeric zero'
-- statement
CREATE TABLE daily_usage (id BIGINT PRIMARY KEY,device_id BIGINT NOT NULL,usage_on DATE NOT NULL,usage_kwh DECIMAL(12,2) NULL COMMENT 'NULL means unavailable, numeric zero means measured no usage',FOREIGN KEY(device_id) REFERENCES devices(id),UNIQUE(device_id,usage_on)) COMMENT='Authoritative counter-reset-corrected local-day usage, not obtainable by summing cumulative raw meter readings'
-- statement
CREATE TABLE tariffs (id BIGINT PRIMARY KEY,site_id BIGINT NOT NULL,valid_from DATE NOT NULL,valid_to DATE NOT NULL,price_per_kwh DECIMAL(10,4) NOT NULL,FOREIGN KEY(site_id) REFERENCES sites(id),UNIQUE(site_id,valid_from)) COMMENT='Synthetic flat tariff effective on [valid_from,valid_to); not a real tiered tariff or market price'
-- statement
CREATE TABLE alerts (id BIGINT PRIMARY KEY,device_id BIGINT NOT NULL,severity VARCHAR(20) NOT NULL,opened_at DATETIME NOT NULL,resolved_at DATETIME NULL,FOREIGN KEY(device_id) REFERENCES devices(id)) COMMENT='Device alerts may remain unresolved; no repair root-cause labels or future failure probabilities'
-- statement
CREATE VIEW v_valid_readings AS
SELECT r.id,r.event_key,r.device_id,r.occurred_at,r.received_at,r.unit,r.reading_value,CASE WHEN r.unit='Wh' THEN r.reading_value/1000 WHEN r.unit='kWh' THEN r.reading_value ELSE NULL END AS normalized_kwh
FROM readings r JOIN (SELECT event_key,MIN(id) AS id FROM readings GROUP BY event_key) k ON r.id=k.id WHERE r.quality='valid'
-- statement
CREATE VIEW v_daily_costs AS
SELECT u.id,u.device_id,d.site_id,s.currency,u.usage_on,u.usage_kwh,t.price_per_kwh,u.usage_kwh*t.price_per_kwh AS cost_amount
FROM daily_usage u JOIN devices d ON u.device_id=d.id JOIN sites s ON d.site_id=s.id JOIN tariffs t ON t.site_id=d.site_id AND u.usage_on>=t.valid_from AND u.usage_on<t.valid_to
