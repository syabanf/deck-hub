DROP INDEX IF EXISTS users_sso_subject_key;
ALTER TABLE IF EXISTS users DROP COLUMN IF EXISTS sso_subject;
