package probe

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"github.com/identw/bird-rtt-keeper/pkg/config"
)

const (
	controlTimeout = 5 * time.Second
	// How long the receiver waits for packets after the sender says it is done:
	// a shaper's queue drains for a while.
	grace = time.Second
	// Receive buffer for the stream: bursts must not be lost on our own socket.
	readBuffer = 4 << 20
	// How long past the planned end the sender keeps writing when its own queue holds it back.
	sendOverrun = 500 * time.Millisecond
)

// Limiter caps the streams a host sends at once, whatever its neighbours ask.
type Limiter chan struct{}

// NewLimiter allows n streams at once.
func NewLimiter(n int) Limiter { return make(Limiter, n) }

func (l Limiter) tryAcquire() bool {
	select {
	case l <- struct{}{}:
		return true
	default:
		return false
	}
}

func (l Limiter) release() { <-l }

// Endpoint is the probe side of one tunnel: it listens on the local tunnel address
// (TCP for control, UDP for streams) and talks only to the peer's tunnel address.
type Endpoint struct {
	local, peer netip.Addr
	port        int
	limiter     Limiter
	started     time.Time

	tcp net.Listener
	udp *net.UDPConn

	mu      sync.Mutex
	recv    *receiving
	sending bool

	// OnResult gets the result of a stream this host sent: the peer's measurement
	// of our outbound direction, with what the peer asked for.
	OnResult func(Request, Result)
}

// Listen opens the sockets. The address may not exist yet (the tunnel comes up later):
// IP_FREEBIND lets the sockets bind anyway.
func Listen(ctx context.Context, local, peer netip.Addr, port int, limiter Limiter) (*Endpoint, error) {
	lc := net.ListenConfig{Control: freebind}
	addr := netip.AddrPortFrom(local, uint16(port)).String()
	tcp, err := lc.Listen(ctx, "tcp4", addr)
	if err != nil {
		return nil, err
	}
	pc, err := lc.ListenPacket(ctx, "udp4", addr)
	if err != nil {
		_ = tcp.Close()
		return nil, err
	}
	udp := pc.(*net.UDPConn)
	_ = udp.SetReadBuffer(readBuffer)
	return &Endpoint{local: local, peer: peer, port: port, limiter: limiter, started: time.Now(), tcp: tcp, udp: udp}, nil
}

func freebind(_, _ string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_IP, syscall.IP_FREEBIND, 1)
	})
	if err != nil {
		return err
	}
	return serr
}

// Serve answers the peer's probes and receives streams until ctx ends.
func (e *Endpoint) Serve(ctx context.Context) {
	go func() {
		<-ctx.Done()
		_ = e.tcp.Close()
		_ = e.udp.Close()
	}()
	go e.readStreams()
	for {
		conn, err := e.tcp.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("probe %s: accept: %v", e.local, err)
			time.Sleep(time.Second)
			continue
		}
		go e.answer(ctx, conn)
	}
}

func (e *Endpoint) now() int64 { return time.Since(e.started).Nanoseconds() }

func (e *Endpoint) readStreams() {
	buf := make([]byte, 65536)
	for {
		n, from, err := e.udp.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if from.Addr() != e.peer {
			continue
		}
		h, err := parseHeader(buf[:n])
		if err != nil {
			continue
		}
		now := e.now()
		e.mu.Lock()
		if e.recv != nil && e.recv.id == h.ID {
			e.recv.add(h, n, now)
		}
		e.mu.Unlock()
	}
}

// answer is the sender side: the peer asks for a stream.
func (e *Endpoint) answer(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	remote, _ := netip.ParseAddrPort(conn.RemoteAddr().String())
	if remote.Addr().Unmap() != e.peer {
		return
	}
	r := bufio.NewReader(conn)
	_ = conn.SetDeadline(time.Now().Add(controlTimeout))
	var start message
	if err := readMessage(r, &start); err != nil || start.Type != "start" {
		return
	}
	req := Request{RateBps: start.RateBps, Duration: time.Duration(start.DurationMs) * time.Millisecond, Size: start.Size}
	if reason := check(req); reason != "" {
		_ = writeMessage(conn, message{Type: "busy", Reason: reason})
		return
	}
	if !e.startSending() {
		_ = writeMessage(conn, message{Type: "busy", Reason: "too many streams"})
		return
	}
	sent, err := func() (int, error) {
		defer e.stopSending()
		if err := writeMessage(conn, message{Type: "ok"}); err != nil {
			return 0, err
		}
		return e.send(ctx, start.ID, req), nil
	}()
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Now().Add(grace + controlTimeout))
	if err := writeMessage(conn, message{Type: "done", Sent: sent}); err != nil {
		return
	}
	var res message
	if err := readMessage(r, &res); err != nil || res.Type != "result" || res.Result == nil {
		return
	}
	if e.OnResult != nil {
		e.OnResult(req, *res.Result)
	}
}

// startSending takes a stream slot of the host and the only one of the tunnel.
func (e *Endpoint) startSending() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sending || !e.limiter.tryAcquire() {
		return false
	}
	e.sending = true
	return true
}

func (e *Endpoint) stopSending() {
	e.mu.Lock()
	e.sending = false
	e.mu.Unlock()
	e.limiter.release()
}

func check(r Request) string {
	switch {
	case r.Size < config.HeaderSize || r.Size > 9000:
		return "bad size"
	case r.Duration <= 0 || r.Duration > config.MaxProbeDuration:
		return "bad duration"
	case r.RateBps <= 0 || r.RateBps > config.MaxProbeRateMbit*1e6:
		return "bad rate"
	}
	return ""
}

// send paces the stream evenly over the duration and reports every planned packet as sent:
// a packet the tunnel could not take in time (a write failed or blocked past the end)
// is lost for the receiver as well.
func (e *Endpoint) send(ctx context.Context, id uint64, req Request) int {
	total := req.Packets()
	interval := req.Duration / time.Duration(total)
	to := netip.AddrPortFrom(e.peer, uint16(e.port))
	buf := make([]byte, req.Size)
	start := time.Now()
	end := start.Add(req.Duration + sendOverrun)
	_ = e.udp.SetWriteDeadline(end)
	defer func() { _ = e.udp.SetWriteDeadline(time.Time{}) }()
	for sent := 0; sent < total && ctx.Err() == nil && time.Now().Before(end); {
		due := min(int(time.Since(start)/interval)+1, total)
		for ; sent < due; sent++ {
			header{ID: id, Seq: uint32(sent), SendNs: e.now()}.put(buf)
			_, _ = e.udp.WriteToUDPAddrPort(buf, to)
		}
		if sent < total {
			time.Sleep(min(interval, time.Millisecond))
		}
	}
	return total
}

// Probe is the receiver side: ask the peer for a stream and measure it.
func (e *Endpoint) Probe(ctx context.Context, req Request) (Result, error) {
	id := rand.Uint64()
	e.mu.Lock()
	if e.recv != nil {
		e.mu.Unlock()
		return Result{}, errors.New("a probe is already running")
	}
	e.recv = newReceiving(id, req.Packets())
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.recv = nil
		e.mu.Unlock()
	}()

	d := net.Dialer{Timeout: controlTimeout, LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(e.local, 0))}
	conn, err := d.DialContext(ctx, "tcp4", netip.AddrPortFrom(e.peer, uint16(e.port)).String())
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(req.Duration + grace + 2*controlTimeout))
	r := bufio.NewReader(conn)

	start := message{Type: "start", ID: id, RateBps: req.RateBps, DurationMs: req.Duration.Milliseconds(), Size: req.Size}
	if err := writeMessage(conn, start); err != nil {
		return Result{}, err
	}
	var reply message
	if err := readMessage(r, &reply); err != nil {
		return Result{}, err
	}
	if reply.Type != "ok" {
		return Result{}, fmt.Errorf("peer refused: %s %s", reply.Type, reply.Reason)
	}
	var done message
	if err := readMessage(r, &done); err != nil || done.Type != "done" {
		return Result{}, fmt.Errorf("no end of stream: %v", err)
	}
	select {
	case <-ctx.Done():
		return Result{}, ctx.Err()
	case <-time.After(grace):
	}

	e.mu.Lock()
	res := e.recv.result(done.Sent, req.Duration)
	e.mu.Unlock()
	_ = writeMessage(conn, message{Type: "result", Result: &res})
	return res, nil
}

func writeMessage(conn net.Conn, m message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = conn.Write(append(b, '\n'))
	return err
}

func readMessage(r *bufio.Reader, m *message) error {
	line, err := r.ReadBytes('\n')
	if err != nil {
		return err
	}
	return json.Unmarshal(line, m)
}
