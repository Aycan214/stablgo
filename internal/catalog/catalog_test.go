package catalog_test

import (
	"testing"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

func replay(t *testing.T, sql string) *catalog.Catalog {
	t.Helper()
	f, err := sqlparse.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	c := catalog.New()
	for _, s := range f.Statements {
		if s.Err != nil {
			t.Fatalf("%s: %v", s.Text, s.Err)
		}
		c.Apply(s.Node, "1.sql")
	}
	return c
}

func TestReplay(t *testing.T) {
	c := replay(t, `
		CREATE TABLE a (id int PRIMARY KEY, x varchar(10), y int CONSTRAINT y_set CHECK (y IS NOT NULL));
		CREATE UNIQUE INDEX ON a (x, y);
		ALTER TABLE a RENAME COLUMN y TO z;
		ALTER TABLE a ALTER COLUMN x TYPE text, ADD COLUMN w bigserial;
		ALTER TABLE a RENAME TO b;
		SET search_path = app, public;
		CREATE TABLE a (n int);
		CREATE TABLE IF NOT EXISTS a (m int);
		CREATE TABLE gone (i int); DROP TABLE gone;
	`)
	b := c.TableNamed("public.b")
	if !b.Known || !b.HasPrimaryKey || !b.Columns["id"].NotNull || !b.Columns["w"].NotNull || b.Columns["x"].Type.String() != "text" {
		t.Errorf("b = %+v", b)
	}
	if !b.ProvesNotNull("z") || b.ProvesNotNull("y") {
		t.Error("the CHECK constraint did not follow the renamed column")
	}
	if i := c.Index("public.a_x_y_idx"); i == nil || i.Table != "public.b" || i.Columns[1] != "z" || !i.Unique {
		t.Errorf("index = %+v", i)
	}
	if a := c.TableNamed("app.a"); !a.Known || a.Columns["n"] == nil || a.Columns["m"] != nil {
		t.Errorf("app.a = %+v", a)
	}
	if c.TableNamed("public.a").Known || c.TableNamed("app.gone").Known {
		t.Error("a renamed or dropped table is still there")
	}
}

func TestPartitions(t *testing.T) {
	c := replay(t, `
		CREATE TABLE p (d date) PARTITION BY RANGE (d);
		CREATE TABLE p1 PARTITION OF p FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
		CREATE TABLE rest PARTITION OF p DEFAULT;
	`)
	if p := c.TableNamed("public.p"); !p.Partitioned || p.DefaultPartition != "public.rest" || c.TableNamed("public.p1").Parent != "public.p" || c.TableNamed("public.p1").Columns["d"] == nil {
		t.Errorf("p = %+v", p)
	}
	c = replay(t, "CREATE TABLE p (d date) PARTITION BY RANGE (d); CREATE TABLE rest PARTITION OF p DEFAULT; ALTER TABLE p DETACH PARTITION rest;")
	if p := c.TableNamed("public.p"); p.DefaultPartition != "" {
		t.Errorf("p = %+v", p)
	}
}
