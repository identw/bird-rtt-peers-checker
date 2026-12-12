package birdsocket

import (
	"bufio"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadStopsOnlyAtTheLastLine(t *testing.T) {
	reply := "1002-peer1  BGP  ---  up  10:00:00  Established\n" +
		"1006-  Neighbor address: 10.0.0.1\n" +
		" Routes: 3 imported, 2 exported\n" +
		"0000 \n" +
		"next reply\n"
	r := bufio.NewReader(strings.NewReader(reply))

	got, err := Read(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got, "0000 \n") || !strings.Contains(got, "Routes: 3 imported") {
		t.Fatalf("reply = %q", got)
	}
}

func TestReadFindsTheEndOfALineSplitAnywhere(t *testing.T) {
	// The old client looked for a code at the start of every chunk it read:
	// a chunk starting inside "10.0.0.1" looked like the end.
	server, client := net.Pipe()
	go func() {
		for _, part := range []string{"1006- Neighbor address: 1", "0252.0.1\n", " BGP state: Established\n", "0000 \n"} {
			_, _ = server.Write([]byte(part))
		}
	}()
	got, err := Read(bufio.NewReader(client))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Established") {
		t.Fatalf("reply cut short: %q", got)
	}
}

func TestReadReturnsErrors(t *testing.T) {
	r := bufio.NewReader(strings.NewReader("8003 No protocols match\n"))
	if _, err := Read(r); err == nil || !strings.Contains(err.Error(), "No protocols match") {
		t.Fatalf("err = %v", err)
	}
}

func TestDialAndQuery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bird.ctl")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("0001 BIRD 2.17 ready.\n"))
		line, _ := bufio.NewReader(conn).ReadString('\n')
		_, _ = conn.Write([]byte("1000-got " + line + "0000 \n"))
		time.Sleep(100 * time.Millisecond)
	}()

	c, err := Dial(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	got, err := c.Query("show status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "got show status") {
		t.Fatalf("reply = %q", got)
	}
}
