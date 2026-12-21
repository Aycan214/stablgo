CREATE TABLE users (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  email varchar(200) NOT NULL,
  username text,
  visits bigint NOT NULL DEFAULT 0
);
CREATE TABLE legacy_sessions (id bigint PRIMARY KEY, user_id bigint REFERENCES users (id));
