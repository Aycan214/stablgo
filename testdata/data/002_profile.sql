SET lock_timeout = '2s';

-- An ORM wrote this after "username" became "user_name" in the model.
ALTER TABLE users DROP COLUMN username, ADD COLUMN user_name text;

ALTER TABLE users ADD COLUMN country text NOT NULL;
ALTER TABLE users ALTER COLUMN email TYPE varchar(100);
CREATE UNIQUE INDEX CONCURRENTLY users_email_key ON users (email);

-- stablgo:ignore data.drop-table reason="empty since the move to Redis" until=2099-12-31
DROP TABLE legacy_sessions;
