-- W System's stable employee id (the id_token `sub`). Accounts are matched on
-- it rather than on email, which can change. NULL for password-only accounts.
ALTER TABLE users ADD COLUMN sso_subject TEXT;
CREATE UNIQUE INDEX users_sso_subject_key ON users (sso_subject) WHERE sso_subject IS NOT NULL;
