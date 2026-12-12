// Package birdsocket talks to the bird control socket.
//
// A reply is a sequence of lines. A line starts with a four-digit code followed by a minus
// (more lines follow) or a space (the last line), or with a space (continues the previous
// code). Codes 0xxx complete an action, 8xxx and 9xxx are errors.
// https://gitlab.nic.cz/labs/bird/-/blob/master/doc/reply_codes
package birdsocket

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"time"
)

// Timeout of one connection, from connect to the end of the last reply.
const Timeout = 10 * time.Second

// Conn is one connection to bird.
type Conn struct {
	conn   net.Conn
	reader *bufio.Reader
}

// Dial connects and reads the greeting.
func Dial(path string) (*Conn, error) {
	conn, err := net.DialTimeout("unix", path, Timeout)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(Timeout))
	c := &Conn{conn: conn, reader: bufio.NewReader(conn)}
	if _, err := c.read(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("greeting: %w", err)
	}
	return c, nil
}

// Close closes the connection.
func (c *Conn) Close() error {
	return c.conn.Close()
}

// Query sends a command and returns the reply, lines as bird sent them.
func (c *Conn) Query(cmd string) (string, error) {
	if _, err := c.conn.Write([]byte(strings.TrimSpace(cmd) + "\n")); err != nil {
		return "", err
	}
	return c.read()
}

func (c *Conn) read() (string, error) {
	return Read(c.reader)
}

// Read reads one reply.
func Read(r *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return "", err
		}
		b.WriteString(line)
		if code, last := lineCode(line); last {
			if code[0] == '8' || code[0] == '9' {
				return b.String(), fmt.Errorf("bird: %s", strings.TrimSpace(line))
			}
			return b.String(), nil
		}
	}
}

// lineCode returns the code of a line and whether it ends the reply.
func lineCode(line string) (string, bool) {
	if len(line) < 5 {
		return "", false
	}
	for _, ch := range line[:4] {
		if ch < '0' || ch > '9' {
			return "", false
		}
	}
	return line[:4], line[4] == ' ' || line[4] == '\n' || line[4] == '\r'
}
