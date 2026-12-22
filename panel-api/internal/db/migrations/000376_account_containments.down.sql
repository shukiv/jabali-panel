ALTER TABLE docker_apps DROP COLUMN contain_stopped;
ALTER TABLE python_apps DROP COLUMN contain_stopped;
ALTER TABLE domains DROP COLUMN contain_disabled;
DROP TABLE IF EXISTS account_containments;