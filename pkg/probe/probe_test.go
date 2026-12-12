package probe

import (
	"context"
	"math"
	"net"
	"net/netip"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.LocalAddr().(*net.UDPAddr).Port
}

func pair(t *testing.T, ctx context.Context) (receiver, sender *Endpoint) {
	t.Helper()
	a, b := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("127.0.0.2")
	port := freePort(t)
	var err error
	if receiver, err = Listen(ctx, a, b, port, NewLimiter(1)); err != nil {
		t.Fatal(err)
	}
	if sender, err = Listen(ctx, b, a, port, NewLimiter(1)); err != nil {
		t.Fatal(err)
	}
	go receiver.Serve(ctx)
	go sender.Serve(ctx)
	return receiver, sender
}

func TestProbeMeasuresTheStreamAndTellsTheSender(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	receiver, sender := pair(t, ctx)
	told := make(chan Result, 1)
	sender.OnResult = func(_ Request, r Result) { told <- r }

	req := Request{RateBps: 20e6, Duration: time.Second, Size: 1200}
	res, err := receiver.Probe(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != req.Packets() || res.Loss > 0.01 {
		t.Fatalf("result %+v, want %d packets without loss", res, req.Packets())
	}
	if math.Abs(res.RateBps-req.RateBps)/req.RateBps > 0.1 {
		t.Fatalf("rate %.0f, want about %.0f", res.RateBps, req.RateBps)
	}
	select {
	case got := <-told:
		if got.Received != res.Received {
			t.Fatalf("sender was told %+v, receiver measured %+v", got, res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the sender never got the result")
	}
}

func TestProbeIsRefusedOverTheLimits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	receiver, _ := pair(t, ctx)

	_, err := receiver.Probe(ctx, Request{RateBps: 10e9, Duration: time.Second, Size: 1200})
	if err == nil {
		t.Fatal("a 10 Gbit/s stream was accepted")
	}
}

func TestResultOfAPolicedStream(t *testing.T) {
	// Half of 1000 packets arrive, evenly over one second.
	r := newReceiving(1, 1000)
	for i := 0; i < 1000; i += 2 {
		r.add(header{ID: 1, Seq: uint32(i), SendNs: int64(i) * 1e6}, 1000, int64(i)*1e6+5e6)
	}
	res := r.result(1000, time.Second)
	if math.Abs(res.Loss-0.5) > 0.001 || math.Abs(res.RateBps-4e6) > 0.1e6 || res.DelayGrowth != 0 {
		t.Fatalf("result %+v", res)
	}
}

func TestResultOfAShapedStream(t *testing.T) {
	// Everything arrives, but each packet waits 1 ms longer than the one before: a queue.
	r := newReceiving(1, 1000)
	for i := 0; i < 1000; i++ {
		r.add(header{ID: 1, Seq: uint32(i), SendNs: int64(i) * 1e6}, 1000, int64(i)*2e6)
	}
	res := r.result(1000, time.Second)
	if res.Loss != 0 || res.DelayGrowth < 800*time.Millisecond || res.RateBps > 4.1e6 {
		t.Fatalf("result %+v", res)
	}
}

func TestResultIgnoresDuplicatesAndStrangers(t *testing.T) {
	r := newReceiving(1, 10)
	r.add(header{ID: 1, Seq: 3}, 100, 1)
	r.add(header{ID: 1, Seq: 3}, 100, 2)
	r.add(header{ID: 1, Seq: 99}, 100, 3)
	if res := r.result(10, time.Second); res.Received != 1 || math.Abs(res.Loss-0.9) > 1e-9 {
		t.Fatalf("result %+v", res)
	}
	if res := newReceiving(1, 10).result(10, time.Second); res.Loss != 1 {
		t.Fatalf("nothing arrived, result %+v", res)
	}
}

func TestHeaderRoundTrip(t *testing.T) {
	b := make([]byte, 100)
	header{ID: 42, Seq: 7, SendNs: -5}.put(b)
	h, err := parseHeader(b)
	if err != nil || h.ID != 42 || h.Seq != 7 || h.SendNs != -5 {
		t.Fatalf("header %+v, %v", h, err)
	}
	if _, err := parseHeader([]byte("hello, this is not a probe packet")); err == nil {
		t.Fatal("garbage parsed")
	}
}
