-- +goose Up
CREATE TABLE audit (at timestamptz, message text);
