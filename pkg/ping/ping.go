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
	Loss float64 // 0..1
	Min  time.Duration
	Avg  time.Duration
	Max  time.Duration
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
	return Stats{Loss: s.PacketLoss / 100, Min: s.MinRtt, Avg: s.AvgRtt, Max: s.MaxRtt}, nil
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
