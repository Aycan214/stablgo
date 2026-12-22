package pgwire

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
)

// The example of RFC 7677, section 3.
func TestSCRAM(t *testing.T) {
	const nonce = "rOprNGfwEbeRWgbNEkqO"
	const first = "r=" + nonce + "%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096"
	s := &scram{password: "pencil", nonce: nonce, clientFirst: "n=user,r=" + nonce}
	got, err := s.answer(first)
	if err != nil || !strings.HasSuffix(got, ",p=dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ=") {
		t.Fatalf("%q, %v", got, err)
	}
	if err := s.verify("v=6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4="); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"v=AAAA", "", "e=other-error"} {
		if s.verify(bad) == nil {
			t.Errorf("a server that answers %q was trusted", bad)
		}
	}
	for _, bad := range []string{"", "r=other,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096", "r=" + nonce + ",s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096", "r=" + nonce + "x,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=999999999"} {
		if _, err := s.answer(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestParseURL(t *testing.T) {
	t.Setenv("PGPASSWORD", "from-env")
	c, err := ParseURL("postgres://ann:p%40ss@db.example.com/shop?sslmode=verify-full")
	if err != nil || c.Host != "db.example.com" || c.Port != "5432" || c.User != "ann" || c.password != "p@ss" || c.Database != "shop" || c.sslMode != "verify-full" {
		t.Errorf("%+v, %v", c, err)
	}
	if c, err = ParseURL("postgresql://ann@[::1]:6000"); err != nil || c.Host != "::1" || c.Port != "6000" || c.password != "from-env" || c.Database != "ann" {
		t.Errorf("%+v, %v", c, err)
	}
	for _, bad := range []string{"", "mysql://a@b/c", "postgres://host/db", "postgres://u:se%cret@h/db", "postgres://u:secret@h/db?sslmode=maybe", "host=h password=secret"} {
		if _, err := ParseURL(bad); err == nil {
			t.Errorf("accepted %q", bad)
		} else if strings.Contains(err.Error(), "cret") {
			t.Errorf("the error repeats the password: %v", err)
		}
	}
}

// server answers the first message of a client with the given bytes.
func server(t *testing.T, answer []byte) Config {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.ReadFull(c, make([]byte, 8))
			_, _ = c.Write(answer)
			_ = c.(*net.TCPConn).CloseWrite()
			_, _ = io.Copy(io.Discard, c)
			c.Close()
		}
	}()
	c, err := ParseURL("postgres://u:hunter2@" + l.Addr().String() + "/d?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func message(kind byte, body string) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(body)+4)), body...)
}

func TestHostileServer(t *testing.T) {
	for name, answer := range map[string][]byte{
		"nothing":            nil,
		"password in clear":  message('R', "\x00\x00\x00\x03"),
		"no known method":    message('R', "\x00\x00\x00\x0aSCRAM-NEW\x00\x00"),
		"huge message":       {'R', 0xff, 0xff, 0xff, 0xff},
		"negative length":    {'R', 0, 0, 0, 0},
		"scram out of order": message('R', "\x00\x00\x00\x0cv=AAAA"),
		"short auth":         message('R', "\x00"),
		"refused":            message('E', "SFATAL\x00C28P01\x00Mpassword authentication failed\x00\x00"),
	} {
		_, err := Connect(context.Background(), server(t, answer))
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Skipping the server's proof must not count as signed in.
	skip := append(message('R', "\x00\x00\x00\x0aSCRAM-SHA-256\x00\x00"), message('R', "\x00\x00\x00\x00")...)
	if _, err := Connect(context.Background(), server(t, append(skip, message('Z', "I")...))); err == nil || !strings.Contains(err.Error(), "skipped") {
		t.Errorf("signed in to a server that proved nothing: %v", err)
	}
}

func FuzzDataRow(f *testing.F) {
	f.Add([]byte{0, 1, 0, 0, 0, 1, 'a'})
	f.Add([]byte{0, 2, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = dataRow(b) })
}
