package trace

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Aycan214/stablgo/internal/pgwire"
)

// Server is a PostgreSQL server that the migrations may write to.
type Server struct {
	Name    string // for the report: "postgres:17-alpine"
	Version string // "17.2"
	Major   int
	cfg     pgwire.Config
	// throwaway is false for a server that somebody else uses as well. Nothing
	// outside the database of this run may change there.
	throwaway bool
	stop      []func()
}

// Stop removes everything that Start made.
func (s *Server) Stop() {
	for _, f := range slices.Backward(s.stop) {
		f()
	}
	s.stop = nil
}

const (
	startTimeout = 90 * time.Second
	pullTimeout  = 10 * time.Minute
	stopTimeout  = 20 * time.Second
)

// Start gets a server. where is "docker", "local", a Docker image, a database
// URL, or empty for the first of Docker and an installed PostgreSQL that
// works. major is the version the migrations run on and image the one the
// project uses itself, if known. say tells people what takes so long.
func Start(ctx context.Context, where string, major int, image string, say func(string)) (*Server, error) {
	switch {
	case strings.HasPrefix(where, "postgres://"), strings.HasPrefix(where, "postgresql://"):
		return useServer(ctx, where)
	case where == "docker":
		return startDocker(ctx, cmp.Or(image, officialImage(major)), say)
	case where == "local":
		return startLocal(ctx, major)
	case where != "":
		if !imageName.MatchString(where) {
			return nil, fmt.Errorf("the trace server must be docker, local, a Docker image or a postgres:// URL, got %q", where)
		}
		return startDocker(ctx, where, say)
	}
	// The same version matters more than the way it is started.
	if dir, found := localBinaries(major); found == major && image == "" {
		if s, err := startIn(ctx, dir); err == nil {
			return s, nil
		}
	}
	s, dockerErr := startDocker(ctx, cmp.Or(image, officialImage(major)), say)
	if dockerErr == nil {
		return s, nil
	}
	s, localErr := startLocal(ctx, major)
	if localErr == nil {
		return s, nil
	}
	return nil, fmt.Errorf("no server to try the migrations on: %w; %w. Start Docker, install PostgreSQL, or name a test server with STABLGO_TRACE_URL", dockerErr, localErr)
}

var imageName = regexp.MustCompile(`^[a-z0-9][\w.-]*(?::[0-9]+)?(?:/[\w.-]+)*(?::[\w.-]+)?(?:@sha256:[0-9a-f]{64})?$`)

func officialImage(major int) string { return fmt.Sprintf("postgres:%d-alpine", major) }

func secret() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// connect waits until the server answers.
func (s *Server) connect(ctx context.Context, alive func() error) error {
	deadline := time.Now().Add(startTimeout)
	for {
		c, err := pgwire.Connect(ctx, s.cfg)
		if err == nil {
			defer c.Close()
			return s.describe(c)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if dead := alive(); dead != nil {
			return dead
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the server didn't start within %s: %w", startTimeout, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (s *Server) describe(c *pgwire.Conn) error {
	rows, err := c.Query("SELECT current_setting('server_version_num'), current_setting('server_version')")
	if err != nil {
		return err
	}
	num, err := strconv.Atoi(rows[0][0])
	if err != nil {
		return err
	}
	s.Major = num / 10000
	s.Version, _, _ = strings.Cut(rows[0][1], " ")
	return nil
}

// useServer makes a database of its own on a server that exists.
func useServer(ctx context.Context, raw string) (*Server, error) {
	cfg, err := pgwire.ParseURL(raw)
	if err != nil {
		return nil, err
	}
	admin, err := pgwire.Connect(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("the trace server: %w", err)
	}
	defer admin.Close()
	s := &Server{Name: cfg.Host}
	if err := s.describe(admin); err != nil {
		return nil, err
	}
	name := "stablgo_trace_" + secret()[:12]
	if _, err := admin.Query("CREATE DATABASE " + name); err != nil {
		return nil, fmt.Errorf("the trace needs a database of its own on %s: %w", cfg.Host, err)
	}
	s.cfg = cfg.WithDatabase(name)
	s.stop = append(s.stop, func() {
		// ctx may be cancelled already, and the database has to go anyway.
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		c, err := pgwire.Connect(ctx, cfg)
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Query("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '" + name + "'")
		_, _ = c.Query("DROP DATABASE IF EXISTS " + name)
	})
	return s, nil
}

func run(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		lines := strings.Split(strings.TrimSpace(errs.String()), "\n")
		if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
			err = errors.New(last)
		}
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

func startDocker(ctx context.Context, image string, say func(string)) (*Server, error) {
	docker, err := exec.LookPath("docker")
	if err != nil {
		return nil, errors.New("Docker is not installed") //nolint:staticcheck // a name
	}
	quick, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := run(quick, nil, docker, "version", "--format", "{{.Server.Version}}"); err != nil {
		return nil, errors.New("Docker is not running") //nolint:staticcheck // a name
	}
	if _, err := run(quick, nil, docker, "image", "inspect", "--format", "{{.Id}}", image); err != nil {
		say("Downloading " + image + " with Docker…")
	}
	password := secret()
	pull, cancel := context.WithTimeout(ctx, pullTimeout)
	defer cancel()
	// The data lives in memory and is gone with the container. PostgreSQL 18
	// moved its folder one level up.
	data := "/var/lib/postgresql/data"
	if m := regexp.MustCompile(`(?:^|[:.\-_]|pg)(\d{2})(?:[.\-_@]|$)`).FindStringSubmatch(image[strings.LastIndex(image, "/")+1:]); m != nil && m[1] >= "18" {
		data = "/var/lib/postgresql"
	}
	id, err := run(pull, []string{"POSTGRES_PASSWORD=" + password}, docker, "run", "--detach", "--rm", "--label", "stablgo=trace", "--publish", "127.0.0.1::5432",
		"--memory", "1g", "--tmpfs", data, "--env", "POSTGRES_PASSWORD", image, "-c", "fsync=off", "-c", "full_page_writes=off", "-c", "synchronous_commit=off")
	if err != nil {
		return nil, fmt.Errorf("docker run %s: %w", image, err)
	}
	s := &Server{Name: image, throwaway: true}
	s.stop = append(s.stop, func() {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		_, _ = run(ctx, nil, docker, "rm", "--force", "--volumes", id)
	})
	address, err := run(ctx, nil, docker, "port", id, "5432/tcp")
	if err == nil {
		address, _, _ = strings.Cut(address, "\n")
		err = s.setURL(strings.TrimSpace(address), "postgres", password)
	}
	if err == nil {
		err = s.connect(ctx, func() error {
			if state, err := run(ctx, nil, docker, "inspect", "--format", "{{.State.Running}}", id); err != nil || state != "true" {
				return fmt.Errorf("%s stopped while it started", image)
			}
			return nil
		})
	}
	if err != nil {
		s.Stop()
		return nil, err
	}
	return s, nil
}

func (s *Server) setURL(address, user, password string) error {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Host: address, Path: "/postgres", RawQuery: "sslmode=disable"}
	var err error
	s.cfg, err = pgwire.ParseURL(u.String())
	return err
}

// binaryFolders are the places where installers put PostgreSQL.
var binaryFolders = map[string][]string{
	"windows": {`C:\Program Files\PostgreSQL\*\bin`},
	"darwin":  {"/opt/homebrew/opt/postgresql@*/bin", "/usr/local/opt/postgresql@*/bin", "/Applications/Postgres.app/Contents/Versions/*/bin", "/Library/PostgreSQL/*/bin"},
	"linux":   {"/usr/lib/postgresql/*/bin", "/usr/pgsql-*/bin"},
}

var folderVersion = regexp.MustCompile(`(\d{2})(?:\.\d+)?[/\\]bin$`)

// localBinaries returns the installed PostgreSQL that is closest to a version;
// a newer one is better than an older one.
func localBinaries(want int) (dir string, major int) {
	found := map[string]int{}
	for _, pattern := range binaryFolders[runtime.GOOS] {
		dirs, _ := filepath.Glob(pattern)
		for _, d := range dirs {
			if m := folderVersion.FindStringSubmatch(d); m != nil && hasServer(d) {
				found[d], _ = strconv.Atoi(m[1])
			}
		}
	}
	if p, err := exec.LookPath("initdb"); err == nil && hasServer(filepath.Dir(p)) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if out, err := run(ctx, nil, p, "--version"); err == nil {
			if m := regexp.MustCompile(`\) (\d{2})`).FindStringSubmatch(out); m != nil {
				found[filepath.Dir(p)], _ = strconv.Atoi(m[1])
			}
		}
	}
	distance := func(v int) int {
		if v < want {
			return 100 + want - v
		}
		return v - want
	}
	for d, v := range found {
		if v >= 12 && (dir == "" || distance(v) < distance(major)) {
			dir, major = d, v
		}
	}
	return dir, major
}

func hasServer(dir string) bool {
	for _, name := range []string{"initdb", "pg_ctl", "postgres"} {
		if _, err := exec.LookPath(filepath.Join(dir, name)); err != nil {
			return false
		}
	}
	return true
}

func startLocal(ctx context.Context, major int) (*Server, error) {
	dir, _ := localBinaries(major)
	if dir == "" {
		return nil, errors.New("PostgreSQL is not installed here") //nolint:staticcheck // a name
	}
	return startIn(ctx, dir)
}

// startIn runs a server of its own from installed programs, with its files in a
// temporary folder.
func startIn(ctx context.Context, bin string) (*Server, error) {
	tmp, err := os.MkdirTemp("", "stablgo-trace-")
	if err != nil {
		return nil, err
	}
	s := &Server{Name: "PostgreSQL in " + bin, throwaway: true}
	s.stop = append(s.stop, func() { _ = os.RemoveAll(tmp) })
	password := secret()
	data, passFile := filepath.Join(tmp, "data"), filepath.Join(tmp, "password")
	fail := func(err error) (*Server, error) {
		s.Stop()
		return nil, fmt.Errorf("PostgreSQL in %s: %w", bin, err)
	}
	if err := os.WriteFile(passFile, []byte(password), 0o600); err != nil {
		return fail(err)
	}
	limited, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	if _, err := run(limited, nil, filepath.Join(bin, "initdb"), "-D", data, "-U", "postgres", "--auth=scram-sha-256", "--pwfile="+passFile, "--encoding=UTF8", "--locale=C", "--no-sync"); err != nil {
		return fail(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail(err)
	}
	address := l.Addr().String()
	_, port, _ := net.SplitHostPort(address)
	_ = l.Close()
	settings := "\nlisten_addresses = '127.0.0.1'\nport = " + port + "\nunix_socket_directories = ''\nfsync = off\nfull_page_writes = off\nsynchronous_commit = off\nlogging_collector = off\n"
	conf, err := os.OpenFile(filepath.Join(data, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fail(err)
	}
	_, err = conf.WriteString(settings)
	if err = errors.Join(err, conf.Close()); err != nil {
		return fail(err)
	}
	ctl := filepath.Join(bin, "pg_ctl")
	if _, err := run(limited, nil, ctl, "-D", data, "-l", filepath.Join(tmp, "log"), "-w", "-t", "60", "start"); err != nil {
		return fail(err)
	}
	s.stop = append(s.stop, func() {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		_, _ = run(ctx, nil, ctl, "-D", data, "-m", "immediate", "-w", "stop")
	})
	if err := s.setURL(address, "postgres", password); err != nil {
		return fail(err)
	}
	if err := s.connect(ctx, func() error { return nil }); err != nil {
		return fail(err)
	}
	if err := s.stepDown(ctx); err != nil {
		return fail(err)
	}
	return s, nil
}

// stepDown continues as a role that is no superuser. A superuser can run
// programs, and this server is no container.
func (s *Server) stepDown(ctx context.Context) error {
	c, err := pgwire.Connect(ctx, s.cfg)
	if err != nil {
		return err
	}
	defer c.Close()
	password := secret()
	if _, err := c.Query("CREATE ROLE stablgo LOGIN CREATEDB CREATEROLE PASSWORD '" + password + "'"); err != nil {
		return err
	}
	if _, err := c.Query("CREATE DATABASE app OWNER stablgo"); err != nil {
		return err
	}
	if err := s.setURL(net.JoinHostPort(s.cfg.Host, s.cfg.Port), "stablgo", password); err != nil {
		return err
	}
	s.cfg = s.cfg.WithDatabase("app")
	return nil
}
