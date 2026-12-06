ALTER TABLE python_apps
  DROP COLUMN suspend_stopped;
ALTER TABLE database_users
  DROP COLUMN suspend_locked;
