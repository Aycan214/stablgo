# Writes the small project that demo.tape records, and goes there.
$dir = Join-Path $env:TEMP 'stablgo-demo'
Remove-Item -Recurse -Force $dir -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force "$dir/db/migrations" | Out-Null
Set-Location $dir
function Save-Demo($name, $sql) { [IO.File]::WriteAllText("$dir/db/migrations/$name", $sql.Replace("`r", '')) }
function Add-Commit($message) { git add . 2>$null; git -c user.name=demo -c user.email=demo@example.com commit -qm $message }

Save-Demo '0001_init.sql' @'
CREATE TABLE users (
    id    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email text NOT NULL
);

CREATE TABLE orders (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id bigint NOT NULL,
    total   numeric(10,2) NOT NULL
);
'@
git init -q -b main .
Add-Commit 'users and orders'

git checkout -q -b orders
Save-Demo '0002_orders.sql' @'
SET lock_timeout = '3s';

CREATE INDEX orders_user_id_idx ON orders (user_id);

ALTER TABLE orders
    ADD CONSTRAINT orders_user_fk FOREIGN KEY (user_id) REFERENCES users (id);
'@
Add-Commit 'orders belong to users'
