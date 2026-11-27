CREATE TABLE departments (id BIGINT PRIMARY KEY,parent_id BIGINT NULL,name VARCHAR(80) NOT NULL,FOREIGN KEY(parent_id) REFERENCES departments(id)) COMMENT='Synthetic organization hierarchy, four levels at maximum'
-- statement
CREATE TABLE locations (id BIGINT PRIMARY KEY,name VARCHAR(80) NOT NULL,country_code CHAR(2) NOT NULL,timezone VARCHAR(60) NOT NULL,currency CHAR(3) NOT NULL) COMMENT='Office locations use local reporting timezones and local payroll currency'
-- statement
CREATE TABLE employees (id BIGINT PRIMARY KEY,employee_no VARCHAR(30) UNIQUE NOT NULL,display_name VARCHAR(80) NOT NULL,manager_id BIGINT NULL,location_id BIGINT NOT NULL,employment_status VARCHAR(20) NOT NULL COMMENT 'active,on_leave,terminated',hired_on DATE NOT NULL,terminated_on DATE NULL,email VARCHAR(120) NULL,FOREIGN KEY(manager_id) REFERENCES employees(id),FOREIGN KEY(location_id) REFERENCES locations(id)) COMMENT='Employee hierarchy with duplicate names; manager may be NULL at the root'
-- statement
CREATE TABLE employee_assignments (id BIGINT PRIMARY KEY,employee_id BIGINT NOT NULL,department_id BIGINT NOT NULL,job_title VARCHAR(80) NOT NULL,valid_from DATE NOT NULL,valid_to DATE NULL COMMENT 'Exclusive upper bound; NULL means current',FOREIGN KEY(employee_id) REFERENCES employees(id),FOREIGN KEY(department_id) REFERENCES departments(id)) COMMENT='Effective-dated department transfers; use valid_from <= date and valid_to > date'
-- statement
CREATE TABLE salary_history (id BIGINT PRIMARY KEY,employee_id BIGINT NOT NULL,valid_from DATE NOT NULL,valid_to DATE NULL COMMENT 'Exclusive upper bound; NULL means latest',currency CHAR(3) NOT NULL,monthly_salary DECIMAL(14,2) NOT NULL,FOREIGN KEY(employee_id) REFERENCES employees(id)) COMMENT='Synthetic sensitive payroll data with salary changes; do not add across currencies'
-- statement
CREATE TABLE projects (id BIGINT PRIMARY KEY,name VARCHAR(80) NOT NULL,status VARCHAR(20) NOT NULL,starts_on DATE NOT NULL,ends_on DATE NULL) COMMENT='Synthetic projects include closed and ongoing projects'
-- statement
CREATE TABLE employee_projects (id BIGINT PRIMARY KEY,employee_id BIGINT NOT NULL,project_id BIGINT NOT NULL,allocation_pct DECIMAL(6,2) NOT NULL,starts_on DATE NOT NULL,ends_on DATE NULL,FOREIGN KEY(employee_id) REFERENCES employees(id),FOREIGN KEY(project_id) REFERENCES projects(id),UNIQUE(employee_id,project_id)) COMMENT='Many-to-many project staffing; intentional over-allocation above 100 percent exists'
-- statement
CREATE TABLE attendance (id BIGINT PRIMARY KEY,employee_id BIGINT NOT NULL,work_date DATE NOT NULL COMMENT 'Local office date',clock_in_utc DATETIME NULL,clock_out_utc DATETIME NULL,hours_worked DECIMAL(6,2) NULL,work_type VARCHAR(20) NOT NULL COMMENT 'office,remote,leave,incomplete',FOREIGN KEY(employee_id) REFERENCES employees(id),UNIQUE(employee_id,work_date)) COMMENT='Attendance includes missing clock-outs, leave, remote work and overnight shifts'
-- statement
CREATE VIEW v_current_employee_profiles AS
SELECT e.id AS employee_id,e.employee_no,e.display_name,e.manager_id,e.employment_status,l.name AS office,l.currency,a.department_id,a.job_title,s.monthly_salary
FROM employees e JOIN locations l ON e.location_id=l.id
JOIN employee_assignments a ON e.id=a.employee_id AND a.valid_to IS NULL
JOIN salary_history s ON e.id=s.employee_id AND s.valid_to IS NULL
