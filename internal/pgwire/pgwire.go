// Package pgwire is a small PostgreSQL client: it connects, signs in and runs
// text queries. stablgo needs no more than that, so it needs no driver.
package pgwire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config says where to connect to. It has no String method on purpose: the
// password must not end up in a message.
type Config struct {
	Host, Port, User, Database string
	password                   string
	sslMode, rootCert          string
	timeout                    time.Duration
}

// ParseURL reads postgres://user:password@host:5432/database?sslmode=require.
// A missing password is taken from PGPASSWORD. Errors never repeat the URL.
func ParseURL(raw string) (Config, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return Config{}, errors.New("the database URL must look like postgres://user:password@host:5432/database (special characters in the password have to be percent-encoded)")
	}
	q := u.Query()
	c := Config{Host: u.Hostname(), Port: u.Port(), User: u.User.Username(), Database: strings.TrimPrefix(u.Path, "/"),
		sslMode: q.Get("sslmode"), rootCert: q.Get("sslrootcert"), timeout: 10 * time.Second}
	if h := q.Get("host"); h != "" {
		c.Host = h // a socket folder, as libpq writes it
	}
	if c.Host == "" {
		c.Host = "localhost"
	}
	if c.Port == "" {
		c.Port = "5432"
	}
	if c.User == "" {
		return Config{}, errors.New("the database URL has no user name")
	}
	if c.Database == "" {
		c.Database = c.User
	}
	var given bool
	if c.password, given = u.User.Password(); !given {
		c.password = os.Getenv("PGPASSWORD")
	}
	switch c.sslMode {
	case "":
		c.sslMode = "prefer"
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		return Config{}, fmt.Errorf("unknown sslmode %q", c.sslMode)
	}
	if s := q.Get("connect_timeout"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 && n < 3600 {
			c.timeout = time.Duration(n) * time.Second
		}
	}
	return c, nil
}

// Where names the server without credentials: "db.example.com/shop".
func (c Config) Where() string { return c.Host + "/" + c.Database }

// WithDatabase returns a config for another database on the same server.
func (c Config) WithDatabase(name string) Config {
	c.Database = name
	return c
}

// Conn is a connection. It is not safe for concurrent use.
type Conn struct {
	net net.Conn
	r   *bufio.Reader
	PID int // the server process
	// Status is the transaction after the last query: 'I' for none, 'T' for an
	// open one, 'E' for one that failed.
	Status byte
	stop   func() bool
}

// Error is what the server answered.
type Error struct{ Severity, Code, Message, Hint string }

func (e *Error) Error() string {
	s := e.Message
	if e.Code != "" {
		s += " (SQLSTATE " + e.Code + ")"
	}
	if e.Hint != "" {
		s += "; " + e.Hint
	}
	return s
}

const (
	protocolVersion = 3 << 16
	sslRequest      = 80877103
	maxMessage      = 256 << 20
)

// Connect opens a connection. Cancelling ctx closes it.
func Connect(ctx context.Context, c Config) (*Conn, error) {
	dial, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	network, address := "tcp", net.JoinHostPort(c.Host, c.Port)
	local := strings.HasPrefix(c.Host, "/")
	if local {
		network, address = "unix", filepath.Join(c.Host, ".s.PGSQL."+c.Port)
	}
	var d net.Dialer
	raw, err := d.DialContext(dial, network, address)
	if err != nil {
		return nil, fmt.Errorf("could not connect to %s: %w", c.Where(), err)
	}
	conn := &Conn{net: raw}
	conn.stop = context.AfterFunc(ctx, func() { _ = conn.net.Close() })
	_ = raw.SetDeadline(time.Now().Add(c.timeout))
	encrypted := local
	if !local && c.sslMode != "disable" && c.sslMode != "allow" {
		if encrypted, err = conn.startTLS(dial, c); err != nil {
			conn.Close()
			return nil, fmt.Errorf("could not encrypt the connection to %s: %w", c.Where(), err)
		}
	}
	conn.r = bufio.NewReader(conn.net)
	if err := conn.login(c, encrypted); err != nil {
		conn.Close()
		return nil, fmt.Errorf("could not sign in to %s: %w", c.Where(), err)
	}
	_ = conn.net.SetDeadline(time.Time{})
	return conn, nil
}

func (c *Conn) startTLS(ctx context.Context, cfg Config) (bool, error) {
	var msg [8]byte
	binary.BigEndian.PutUint32(msg[:], 8)
	binary.BigEndian.PutUint32(msg[4:], sslRequest)
	if _, err := c.net.Write(msg[:]); err != nil {
		return false, err
	}
	// One byte and no more: nothing sent in the clear may be read as part of
	// the encrypted session.
	var answer [1]byte
	if _, err := io.ReadFull(c.net, answer[:]); err != nil {
		return false, err
	}
	if answer[0] != 'S' {
		if cfg.sslMode == "prefer" {
			return false, nil
		}
		return false, errors.New("the server doesn't support TLS")
	}
	// As in libpq, only the verify modes check who the server is.
	conf := &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: cfg.sslMode != "verify-full"}
	if cfg.rootCert != "" && cfg.rootCert != "system" {
		pem, err := os.ReadFile(cfg.rootCert)
		if err != nil {
			return false, err
		}
		conf.RootCAs = x509.NewCertPool()
		if !conf.RootCAs.AppendCertsFromPEM(pem) {
			return false, fmt.Errorf("%s has no certificate", cfg.rootCert)
		}
	}
	if cfg.sslMode == "verify-ca" {
		conf.VerifyConnection = func(s tls.ConnectionState) error {
			opts := x509.VerifyOptions{Roots: conf.RootCAs, Intermediates: x509.NewCertPool()}
			for _, cert := range s.PeerCertificates[1:] {
				opts.Intermediates.AddCert(cert)
			}
			_, err := s.PeerCertificates[0].Verify(opts)
			return err
		}
	}
	secure := tls.Client(c.net, conf)
	if err := secure.HandshakeContext(ctx); err != nil {
		return false, err
	}
	c.net = secure
	return true, nil
}

func (c *Conn) login(cfg Config, encrypted bool) error {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(protocolVersion))
	for _, kv := range [][2]string{{"user", cfg.User}, {"database", cfg.Database}, {"application_name", "stablgo"}, {"client_encoding", "UTF8"}} {
		b.WriteString(kv[0] + "\x00" + kv[1] + "\x00")
	}
	b.WriteByte(0)
	if err := c.send(0, b.Bytes()); err != nil {
		return err
	}
	var auth *scram
	for {
		kind, body, err := c.receive()
		if err != nil {
			return err
		}
		switch kind {
		case 'E':
			return serverError(body)
		case 'K':
			if len(body) >= 4 {
				c.PID = int(binary.BigEndian.Uint32(body))
			}
		case 'Z':
			if auth != nil && !auth.done {
				return errors.New("the server skipped a step of the sign-in")
			}
			c.Status = 'I'
			return nil
		case 'R':
			if len(body) < 4 {
				return errMalformed
			}
			if err := c.authenticate(cfg, encrypted, &auth, binary.BigEndian.Uint32(body), body[4:]); err != nil {
				return err
			}
		}
	}
}

var errMalformed = errors.New("the server sent a message stablgo doesn't understand")

func (c *Conn) authenticate(cfg Config, encrypted bool, auth **scram, step uint32, data []byte) error {
	if step != 0 && step != 12 && cfg.password == "" {
		return errors.New("the server asks for a password: put it in the URL or in PGPASSWORD")
	}
	switch step {
	case 0: // signed in
		return nil
	case 3:
		if !encrypted {
			return errors.New("the server asks for the password in the clear on a connection without encryption; use sslmode=require")
		}
		return c.send('p', []byte(cfg.password+"\x00"))
	case 5:
		if len(data) < 4 {
			return errMalformed
		}
		return c.send('p', []byte("md5"+md5Hex(md5Hex(cfg.password+cfg.User)+string(data[:4]))+"\x00"))
	case 10:
		if !strings.Contains("\x00"+string(data), "\x00SCRAM-SHA-256\x00") {
			return errors.New("the server offers no sign-in method that stablgo knows")
		}
		s, err := newSCRAM(cfg.password)
		if err != nil {
			return err
		}
		*auth = s
		first := "n,," + s.clientFirst
		msg := append([]byte("SCRAM-SHA-256\x00"), 0, 0, 0, 0)
		binary.BigEndian.PutUint32(msg[len(msg)-4:], uint32(len(first)))
		return c.send('p', append(msg, first...))
	case 11:
		if *auth == nil {
			return errMalformed
		}
		final, err := (*auth).answer(string(data))
		if err != nil {
			return err
		}
		return c.send('p', []byte(final))
	case 12:
		if *auth == nil {
			return errMalformed
		}
		return (*auth).verify(string(data))
	}
	return fmt.Errorf("the server asks for sign-in method %d, which stablgo doesn't support", step)
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s)) // what the protocol asks for
	return hex.EncodeToString(sum[:])
}

// scram is the client side of SCRAM-SHA-256 (RFC 5802, 7677).
type scram struct {
	password, nonce, clientFirst string
	serverSignature              []byte
	done                         bool
}

func newSCRAM(password string) (*scram, error) {
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	nonce := base64.StdEncoding.EncodeToString(raw)
	return &scram{password: password, nonce: nonce, clientFirst: "n=,r=" + nonce}, nil
}

func (s *scram) answer(serverFirst string) (string, error) {
	fields := map[string]string{}
	for _, part := range strings.Split(serverFirst, ",") {
		if k, v, ok := strings.Cut(part, "="); ok {
			fields[k] = v
		}
	}
	salt, err := base64.StdEncoding.DecodeString(fields["s"])
	iterations, err2 := strconv.Atoi(fields["i"])
	if err != nil || err2 != nil || len(salt) == 0 || iterations < 1 || iterations > 10_000_000 || !strings.HasPrefix(fields["r"], s.nonce) || len(fields["r"]) == len(s.nonce) {
		return "", errMalformed
	}
	salted, err := pbkdf2.Key(sha256.New, s.password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	withoutProof := "c=biws,r=" + fields["r"]
	message := s.clientFirst + "," + serverFirst + "," + withoutProof
	clientKey := sign(salted, "Client Key")
	stored := sha256.Sum256(clientKey)
	proof := sign(stored[:], message)
	for i := range proof {
		proof[i] ^= clientKey[i]
	}
	s.serverSignature = sign(sign(salted, "Server Key"), message)
	return withoutProof + ",p=" + base64.StdEncoding.EncodeToString(proof), nil
}

// verify makes sure that the server knows the password as well.
func (s *scram) verify(serverFinal string) error {
	v, ok := strings.CutPrefix(serverFinal, "v=")
	got, err := base64.StdEncoding.DecodeString(v)
	if !ok || err != nil || s.serverSignature == nil || !hmac.Equal(got, s.serverSignature) {
		return errors.New("the server could not prove that it knows the password")
	}
	s.done = true
	return nil
}

func sign(key []byte, message string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(message))
	return h.Sum(nil)
}

func (c *Conn) send(kind byte, body []byte) error {
	msg := make([]byte, 0, len(body)+5)
	if kind != 0 {
		msg = append(msg, kind)
	}
	msg = binary.BigEndian.AppendUint32(msg, uint32(len(body)+4))
	_, err := c.net.Write(append(msg, body...))
	return err
}

func (c *Conn) receive() (kind byte, body []byte, err error) {
	var head [5]byte
	if _, err := io.ReadFull(c.r, head[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[1:])
	if n < 4 || n > maxMessage {
		return 0, nil, errMalformed
	}
	body = make([]byte, n-4)
	_, err = io.ReadFull(c.r, body)
	return head[0], body, err
}

func serverError(body []byte) *Error {
	e := &Error{}
	for _, field := range strings.Split(string(body), "\x00") {
		if field == "" {
			continue
		}
		switch field[0] {
		case 'V':
			e.Severity = field[1:]
		case 'C':
			e.Code = field[1:]
		case 'M':
			e.Message = field[1:]
		case 'H':
			e.Hint = field[1:]
		}
	}
	return e
}

// Query runs SQL, which may be several statements, and returns the rows of
// all of them as text; NULL is "".
func (c *Conn) Query(sql string) ([][]string, error) {
	if strings.ContainsRune(sql, 0) {
		return nil, errors.New("the SQL contains a zero byte")
	}
	if err := c.send('Q', []byte(sql+"\x00")); err != nil {
		return nil, err
	}
	var rows [][]string
	var failed error
	for {
		kind, body, err := c.receive()
		if err != nil {
			return rows, err
		}
		switch kind {
		case 'D':
			row, err := dataRow(body)
			if err != nil {
				return rows, err
			}
			rows = append(rows, row)
		case 'E':
			failed = serverError(body)
		case 'G': // COPY FROM STDIN: there is no data to give
			if err := c.send('f', []byte("no data\x00")); err != nil {
				return rows, err
			}
		case 'Z':
			if len(body) == 1 {
				c.Status = body[0]
			}
			return rows, failed
		}
	}
}

func dataRow(body []byte) ([]string, error) {
	if len(body) < 2 {
		return nil, errMalformed
	}
	row := make([]string, binary.BigEndian.Uint16(body))
	body = body[2:]
	for i := range row {
		if len(body) < 4 {
			return nil, errMalformed
		}
		n := int32(binary.BigEndian.Uint32(body))
		if body = body[4:]; n < 0 {
			continue
		}
		if int(n) > len(body) {
			return nil, errMalformed
		}
		row[i], body = string(body[:n]), body[n:]
	}
	return row, nil
}

// Close ends the session.
func (c *Conn) Close() {
	if c.stop != nil {
		c.stop()
	}
	_ = c.net.SetDeadline(time.Now().Add(time.Second))
	_ = c.send('X', nil)
	_ = c.net.Close()
}
