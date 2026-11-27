CREATE TABLE organizations (id BIGINT PRIMARY KEY,name VARCHAR(80) NOT NULL,timezone VARCHAR(60) NOT NULL,created_at DATETIME NOT NULL COMMENT 'UTC',deleted_at DATETIME NULL) COMMENT='Synthetic SaaS tenants; timezone is the reporting timezone, not the storage timezone'
-- statement
CREATE TABLE users (id BIGINT PRIMARY KEY,display_name VARCHAR(80) NOT NULL,email VARCHAR(120) NULL,created_at DATETIME NOT NULL COMMENT 'UTC') COMMENT='Synthetic end users; names may repeat, email may be NULL'
-- statement
CREATE TABLE memberships (id BIGINT PRIMARY KEY,organization_id BIGINT NOT NULL,user_id BIGINT NOT NULL,role VARCHAR(20) NOT NULL,joined_at DATETIME NOT NULL,left_at DATETIME NULL,FOREIGN KEY(organization_id) REFERENCES organizations(id),FOREIGN KEY(user_id) REFERENCES users(id),UNIQUE(organization_id,user_id)) COMMENT='Many-to-many users/organizations; left_at marks inactive membership'
-- statement
CREATE TABLE plans (id BIGINT PRIMARY KEY,name VARCHAR(50) NOT NULL,billing_cycle VARCHAR(20) NOT NULL COMMENT 'monthly,annual',currency CHAR(3) NOT NULL,price DECIMAL(12,2) NOT NULL COMMENT 'Price per billing cycle, not always monthly') COMMENT='Annual prices must not be compared directly with monthly MRR'
-- statement
CREATE TABLE subscriptions (id BIGINT PRIMARY KEY,organization_id BIGINT NOT NULL,plan_id BIGINT NOT NULL,status VARCHAR(20) NOT NULL COMMENT 'trial,active,past_due,cancelled',started_at DATETIME NOT NULL,cancelled_at DATETIME NULL,seats INT NOT NULL,FOREIGN KEY(organization_id) REFERENCES organizations(id),FOREIGN KEY(plan_id) REFERENCES plans(id)) COMMENT='Organizations can have multiple subscriptions; current state does not reconstruct historical churn'
-- statement
CREATE TABLE subscription_events (id BIGINT PRIMARY KEY,subscription_id BIGINT NOT NULL,event_type VARCHAR(30) NOT NULL COMMENT 'created,upgraded,downgraded,cancelled',occurred_at DATETIME NOT NULL COMMENT 'UTC',old_plan_id BIGINT NULL,new_plan_id BIGINT NULL,FOREIGN KEY(subscription_id) REFERENCES subscriptions(id),FOREIGN KEY(old_plan_id) REFERENCES plans(id),FOREIGN KEY(new_plan_id) REFERENCES plans(id)) COMMENT='Subscription lifecycle history includes upgrades and churn'
-- statement
CREATE TABLE usage_events (id BIGINT PRIMARY KEY,event_key VARCHAR(70) NOT NULL COMMENT 'Deduplication key, deliberately not unique',organization_id BIGINT NOT NULL,user_id BIGINT NULL,event_name VARCHAR(30) NOT NULL,billed_units INT NOT NULL,occurred_at DATETIME NOT NULL COMMENT 'UTC event time',received_at DATETIME NOT NULL COMMENT 'UTC ingress time, may be delayed',properties JSON NULL,FOREIGN KEY(organization_id) REFERENCES organizations(id),FOREIGN KEY(user_id) REFERENCES users(id),INDEX idx_usage_key(event_key),INDEX idx_usage_time(organization_id,occurred_at)) COMMENT='Contains duplicated and late-arriving events; service events can have NULL user_id'
-- statement
CREATE TABLE monthly_mrr_snapshots (id BIGINT PRIMARY KEY,organization_id BIGINT NOT NULL,month_start DATE NOT NULL,currency CHAR(3) NOT NULL,mrr_amount DECIMAL(12,2) NOT NULL COMMENT 'Contract recurring revenue normalized to one month; excludes one-off usage fees',active_subscriptions INT NOT NULL,FOREIGN KEY(organization_id) REFERENCES organizations(id),UNIQUE(organization_id,month_start)) COMMENT='Historical month-start snapshots, including zero revenue after churn'
-- statement
CREATE VIEW v_deduplicated_usage AS
SELECT event_key,MIN(organization_id) AS organization_id,MIN(user_id) AS user_id,MIN(event_name) AS event_name,MIN(billed_units) AS billed_units,MIN(occurred_at) AS occurred_at,MIN(received_at) AS first_received_at
FROM usage_events GROUP BY event_key
