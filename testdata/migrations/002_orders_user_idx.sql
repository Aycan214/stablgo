-- Alone in its file: CONCURRENTLY cannot run in a transaction.
CREATE INDEX CONCURRENTLY orders_user_id_idx ON orders (user_id);
