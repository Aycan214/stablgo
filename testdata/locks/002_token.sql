ALTER TABLE users ADD COLUMN token uuid NOT NULL DEFAULT gen_random_uuid();
ALTER TABLE users ALTER COLUMN email SET NOT NULL;
CREATE INDEX orders_user_id_idx ON orders (user_id);
