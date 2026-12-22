package rpc

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	for _, lines := range []bool{true, false} {
		var b bytes.Buffer
		w := NewConn(nil, &b, lines)
		big := strings.Repeat("ö\n", 100_000)
		if err := errors.Join(w.Notify("a", map[string]string{"x": big}), w.Request("b", nil), w.Reply([]byte("7"), 1, nil), w.Reply(nil, nil, errors.New("no"))); err != nil {
			t.Fatal(err)
		}
		r := NewConn(&b, nil, lines)
		m, err := r.Read()
		if err != nil || m.Method != "a" || len(m.ID) != 0 || !strings.Contains(string(m.Params), `ö\n`) {
			t.Fatalf("%v", err)
		}
		if m, err = r.Read(); err != nil || m.Method != "b" || len(m.ID) == 0 {
			t.Fatalf("%+v %v", m, err)
		}
		if m, err = r.Read(); err != nil || string(m.ID) != "7" || string(m.Result) != "1" {
			t.Fatalf("%+v %v", m, err)
		}
		if m, err = r.Read(); err != nil || m.Error == nil || m.Error.Code != InternalError {
			t.Fatalf("%+v %v", m, err)
		}
		if _, err = r.Read(); !errors.Is(err, io.EOF) {
			t.Error(err)
		}
	}
}

func TestBadInput(t *testing.T) {
	r := NewConn(strings.NewReader("nonsense\n\n{\"id\":1,\"method\":\"x\"}"), nil, true)
	var bad *Error
	if _, err := r.Read(); !errors.As(err, &bad) || bad.Code != ParseError {
		t.Error(err)
	}
	if m, err := r.Read(); err != nil || m.Method != "x" {
		t.Errorf("a last line without its end: %v", err)
	}
	for _, s := range []string{"Content-Length: x\r\n\r\n", "Content-Length: 99999999999\r\n\r\n", "Content-Length: 5\r\n\r\n{}", "Other: 1\r\n\r\n"} {
		if _, err := NewConn(strings.NewReader(s), nil, false).Read(); err == nil || errors.As(err, &bad) && bad.Code == ParseError && s[0] == 'X' {
			t.Errorf("%q: %v", s, err)
		}
	}
	if m, err := NewConn(strings.NewReader("content-length: 2\r\nContent-Type: x\r\n\r\n{}"), nil, false).Read(); err != nil || m == nil {
		t.Error(err)
	}
}
