// Package rpc speaks JSON-RPC 2.0 over a pair of streams, with the two ways to
// tell messages apart that editors (LSP) and agents (MCP) use.
package rpc

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// Error codes of JSON-RPC and the Language Server Protocol.
const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
	Cancelled      = -32800
)

// maxMessage bounds one message; the biggest migrations are a few megabytes.
const maxMessage = 64 << 20

// Message is a request, a notification (no ID) or a response (no Method).
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is a JSON-RPC error.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// Errorf makes an error with a code.
func Errorf(code int, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Conn reads and writes messages. Writing is safe from several goroutines.
type Conn struct {
	r      *bufio.Reader
	mu     sync.Mutex
	w      io.Writer
	lines  bool // one message per line (MCP) instead of Content-Length (LSP)
	nextID int
}

// NewConn uses headers with a Content-Length, or with lines set, one line per
// message.
func NewConn(r io.Reader, w io.Writer, lines bool) *Conn {
	return &Conn{r: bufio.NewReaderSize(r, 64<<10), w: w, lines: lines}
}

// Read returns the next message. After an *Error the stream is still usable;
// any other error, io.EOF included, ends it.
func (c *Conn) Read() (*Message, error) {
	body, err := c.body()
	if err != nil {
		return nil, err
	}
	m := &Message{}
	if err := json.Unmarshal(body, m); err != nil {
		return nil, Errorf(ParseError, "not a JSON-RPC message: %v", err)
	}
	return m, nil
}

func (c *Conn) body() ([]byte, error) {
	if c.lines {
		for {
			var line []byte
			for {
				part, err := c.r.ReadSlice('\n')
				line = append(line, part...)
				if len(line) > maxMessage {
					return nil, errors.New("the message is too long")
				}
				if err == nil {
					break
				}
				if !errors.Is(err, bufio.ErrBufferFull) {
					if len(strings.TrimSpace(string(line))) > 0 && errors.Is(err, io.EOF) {
						return line, nil
					}
					return nil, err
				}
			}
			if len(strings.TrimSpace(string(line))) > 0 {
				return line, nil
			}
		}
	}
	length := -1
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if line = strings.TrimRight(line, "\r\n"); line == "" {
			if length >= 0 {
				break
			}
			continue
		}
		if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(name, "Content-Length") {
			if length, err = strconv.Atoi(strings.TrimSpace(value)); err != nil || length < 0 || length > maxMessage {
				return nil, fmt.Errorf("Content-Length %q is not valid", strings.TrimSpace(value))
			}
		}
	}
	body := make([]byte, length)
	_, err := io.ReadFull(c.r, body)
	return body, err
}

func (c *Conn) write(m Message) error {
	m.JSONRPC = "2.0"
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lines {
		_, err = c.w.Write(append(body, '\n'))
		return err
	}
	_, err = c.w.Write(append([]byte(fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))), body...))
	return err
}

// Reply answers a request with a result, or with err if it is set.
func (c *Conn) Reply(id json.RawMessage, result any, err error) error {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			e = Errorf(InternalError, "%v", err)
		}
		return c.write(Message{ID: id, Error: e})
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return c.write(Message{ID: id, Result: raw})
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.write(Message{Method: method, Params: raw})
}

// Request asks the other side. The answer arrives through Read and is not
// matched here.
func (c *Conn) Request(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.nextID++
	id := json.RawMessage(strconv.Quote("stablgo-" + strconv.Itoa(c.nextID)))
	c.mu.Unlock()
	return c.write(Message{ID: id, Method: method, Params: raw})
}
