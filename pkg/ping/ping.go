// Package ping measures loss and latency of a tunnel without load.
package ping

import (
	"context"
	"fmt"
	"time"

	probing "github.com/prometheus-community/pro-bing"
)

// Stats of one window.
type Stats struct {
	Loss     float64 // 0..1
	Sent     int
	Received int
	Min      time.Duration
	Avg      time.Duration
	Max      time.Duration
}

// Window pings addr from source every interval for the window and returns the stats.
func Window(ctx context.Context, source, addr string, interval, window time.Duration) (Stats, error) {
	p, err := probing.NewPinger(addr)
	if err != nil {
		return Stats{}, fmt.Errorf("create pinger: %w", err)
	}
	p.SetPrivileged(true)
	p.Source = source
	p.Interval = interval
	p.Count = int(window / interval)
	// The last reply may come a bit after the last request.
	p.Timeout = window + 2*time.Second
	if err := p.RunWithContext(ctx); err != nil {
		return Stats{}, fmt.Errorf("ping: %w", err)
	}
	s := p.Statistics()
	return Stats{Loss: s.PacketLoss / 100, Sent: s.PacketsSent, Received: s.PacketsRecv,
		Min: s.MinRtt, Avg: s.AvgRtt, Max: s.MaxRtt}, nil
}

// Baseline is the lowest RTT of the tunnel over a day: what the path gives without queues.
// It keeps the minimum of each hour.
type Baseline struct {
	hours [24]time.Duration
	hour  int64 // the hour hours[hour%24] belongs to
}

// Add records the minimum RTT of a window.
func (b *Baseline) Add(at time.Time, rtt time.Duration) {
	if rtt <= 0 {
		return
	}
	h := at.Unix() / 3600
	if h != b.hour {
		// Clear the hours that passed without data, at most the whole day.
		for i := b.hour + 1; i <= h && i <= b.hour+24; i++ {
			b.hours[i%24] = 0
		}
		if h-b.hour > 24 {
			b.hours = [24]time.Duration{}
		}
		b.hour = h
	}
	cur := &b.hours[h%24]
	if *cur == 0 || rtt < *cur {
		*cur = rtt
	}
}

// Value is the lowest RTT of the last day, 0 without data.
func (b *Baseline) Value() time.Duration {
	var v time.Duration
	for _, d := range b.hours {
		if d > 0 && (v == 0 || d < v) {
			v = d
		}
	}
	return v
}

// History sums the packets of the windows within a span: the loss over minutes, where one
// window holds too few packets to tell 1 % from 3 %.
type History struct {
	span    time.Duration
	windows []window
}

type window struct {
	at             time.Time
	sent, received int
}

// NewHistory keeps the windows of the last span.
func NewHistory(span time.Duration) *History {
	return &History{span: span}
}

// Add records a window that ended at at.
func (h *History) Add(at time.Time, sent, received int) {
	h.windows = append(h.windows, window{at, sent, min(received, sent)})
	keep := 0
	for keep < len(h.windows) && at.Sub(h.windows[keep].at) >= h.span {
		keep++
	}
	h.windows = h.windows[keep:]
}

// Loss is the loss over the span and the packets it counts.
func (h *History) Loss() (loss float64, sent int) {
	received := 0
	for _, w := range h.windows {
		sent += w.sent
		received += w.received
	}
	if sent == 0 {
		return 0, 0
	}
	return 1 - float64(received)/float64(sent), sent
}
