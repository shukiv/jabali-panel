CREATE TABLE wp_repair_runs (
    id CHAR(26) NOT NULL PRIMARY KEY,
    install_id CHAR(26) NOT NULL,
    integrity_run_id CHAR(26) NOT NULL,
    state VARCHAR(16) NOT NULL DEFAULT 'running',
    file_count INT NOT NULL DEFAULT 0,
    requested_by CHAR(26) NOT NULL DEFAULT '',
    result MEDIUMTEXT NULL,
    error_text VARCHAR(1024) NOT NULL DEFAULT '',
    started_at DATETIME NULL,
    finished_at DATETIME NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    INDEX idx_wp_repair_install_created (install_id, created_at),
    CONSTRAINT fk_wp_repair_install FOREIGN KEY (install_id) REFERENCES application_installs(id) ON DELETE CASCADE
);
