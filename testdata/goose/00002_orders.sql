-- +goose Up
CREATE TABLE "Order" (
  id serial PRIMARY KEY,
  user_id bigint REFERENCES users (id),
  placed timestamp,
  payload json
);
CREATE ROLE reports LOGIN PASSWORD 'not-a-real-password';
COMMIT;
-- +goose Down
DROP TABLE "Order";
