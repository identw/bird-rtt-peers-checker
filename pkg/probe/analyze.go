package probe

import (
	"slices"
	"time"
)

// receiving collects the packets of one probe.
type receiving struct {
	id       uint64
	seen     []bool
	received int
	bytes    int
	first    int64 // arrival times, receiver's monotonic nanoseconds
	last     int64
	delays   []int64 // arrival − send time, in arrival order; constant clock offset included
}

func newReceiving(id uint64, packets int) *receiving {
	return &receiving{id: id, seen: make([]bool, packets), delays: make([]int64, 0, packets)}
}

func (r *receiving) add(h header, size int, now int64) {
	if int(h.Seq) >= len(r.seen) || r.seen[h.Seq] {
		return
	}
	r.seen[h.Seq] = true
	if r.received == 0 {
		r.first = now
	}
	r.last = now
	r.received++
	r.bytes += size
	r.delays = append(r.delays, now-h.SendNs)
}

// result turns what arrived into a Result. sent is what the sender reported.
func (r *receiving) result(sent int, duration time.Duration) Result {
	res := Result{Sent: sent, Received: r.received}
	if sent > 0 {
		res.Loss = max(0, 1-float64(r.received)/float64(sent))
	}
	if r.received == 0 {
		res.Loss = 1
		return res
	}
	// A policer spreads the arrivals over the probe, a shaper stretches them past its end.
	span := max(time.Duration(r.last-r.first), duration)
	res.RateBps = float64(r.bytes*8) / span.Seconds()
	res.DelayGrowth = delayGrowth(r.delays)
	return res
}

// delayGrowth compares the delay at the end of the stream with the delay at its start:
// a queue filling up along the path (a shaper) makes it grow. Medians of the first and the
// last tenth keep single late packets out. The clock offset between hosts cancels.
func delayGrowth(delays []int64) time.Duration {
	if len(delays) < 20 {
		return 0
	}
	k := len(delays) / 10
	growth := median(delays[len(delays)-k:]) - median(delays[:k])
	return time.Duration(max(growth, 0))
}

func median(v []int64) int64 {
	s := slices.Clone(v)
	slices.Sort(s)
	return s[len(s)/2]
}
