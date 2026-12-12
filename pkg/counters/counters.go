// Package counters reads the statistics of a network interface and keeps what the checks need:
// the receive rate the tunnel showed and the growth of its error counters.
package counters

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Root of the interface statistics; tests point it elsewhere.
var Root = "/sys/class/net"

// Names of the counters read, as in /sys/class/net/<iface>/statistics.
var (
	Traffic = []string{"rx_bytes", "tx_bytes", "rx_packets", "tx_packets"}
	// Errors that point at the tunnel. Drops are only shown: an interface drops a
	// packet of an unknown protocol, too.
	Errors = []string{"rx_errors", "tx_errors", "tx_carrier_errors", "collisions"}
	Drops  = []string{"rx_dropped", "tx_dropped"}
)

// Sample is the counters at one moment.
type Sample struct {
	At     time.Time
	Values map[string]uint64
}

// Read reads the counters of an interface. ok is false when the interface does not exist.
func Read(iface string, at time.Time) (Sample, bool) {
	s := Sample{At: at, Values: map[string]uint64{}}
	dir := filepath.Join(Root, iface, "statistics")
	if _, err := os.Stat(dir); err != nil {
		return s, false
	}
	for _, group := range [][]string{Traffic, Errors, Drops} {
		for _, name := range group {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
			if err == nil {
				s.Values[name] = v
			}
		}
	}
	return s, true
}

// Tracker follows one interface between samples.
type Tracker struct {
	last     *Sample
	errors   []point // total errors at each sample within the window
	window   time.Duration
	peak     float64 // highest receive rate since the last Reset, bit/s
	rate     float64 // receive rate of the last interval, bit/s
	excluded time.Time
}

type point struct {
	at    time.Time
	total uint64
}

// NewTracker keeps error growth over window.
func NewTracker(window time.Duration) *Tracker {
	return &Tracker{window: window}
}

// Exclude keeps the intervals that overlap [now, until] out of the peak: our own probe
// is not traffic that proves anything.
func (t *Tracker) Exclude(until time.Time) {
	t.excluded = until
}

// Add takes a new sample.
func (t *Tracker) Add(s Sample) {
	var total uint64
	for _, name := range Errors {
		total += s.Values[name]
	}
	t.errors = append(t.errors, point{s.At, total})
	for len(t.errors) > 1 && s.At.Sub(t.errors[1].at) >= t.window {
		t.errors = t.errors[1:]
	}

	if t.last != nil {
		d := s.At.Sub(t.last.At).Seconds()
		cur, prev := s.Values["rx_bytes"], t.last.Values["rx_bytes"]
		if d > 0 && cur >= prev {
			t.rate = float64(cur-prev) * 8 / d
			if t.last.At.After(t.excluded) {
				t.peak = max(t.peak, t.rate)
			}
		} else {
			// The counter went back: the interface was recreated.
			t.rate = 0
		}
	}
	t.last = &s
}

// Rate is the receive rate of the last interval, bit/s.
func (t *Tracker) Rate() float64 { return t.rate }

// Peak is the highest receive rate since the last Reset, bit/s.
func (t *Tracker) Peak() float64 { return t.peak }

// Reset starts a new peak.
func (t *Tracker) Reset() { t.peak = 0 }

// ErrorGrowth is how many errors appeared within the window. A counter that went back
// (the interface was recreated) counts from zero.
func (t *Tracker) ErrorGrowth() uint64 {
	if len(t.errors) < 2 {
		return 0
	}
	first, last := t.errors[0].total, t.errors[len(t.errors)-1].total
	if last < first {
		return last
	}
	return last - first
}

// Last is the last sample, nil before the first one.
func (t *Tracker) Last() *Sample { return t.last }
