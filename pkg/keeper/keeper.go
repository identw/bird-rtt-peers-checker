// Package keeper runs the checks of every tunnel and exports what they find. With the penalty
// on it also lowers the BGP preference of the tunnels that fail (see penalty.go); otherwise it
// does not change anything in bird.
package keeper

import (
	"context"
	"fmt"
	"log"
	"math/rand/v2"
	"net/netip"
	"sync"
	"time"

	"github.com/identw/bird-rtt-keeper/pkg/bird"
	"github.com/identw/bird-rtt-keeper/pkg/config"
	"github.com/identw/bird-rtt-keeper/pkg/counters"
	"github.com/identw/bird-rtt-keeper/pkg/metrics"
	"github.com/identw/bird-rtt-keeper/pkg/ping"
	"github.com/identw/bird-rtt-keeper/pkg/probe"
	"github.com/identw/bird-rtt-keeper/pkg/wg"
)

const (
	counterInterval = 10 * time.Second
	birdInterval    = 30 * time.Second
	listenRetry     = 30 * time.Second
	// WireGuard renews the handshake every 2 minutes while packets flow; BGP and BFD
	// always flow.
	maxHandshakeAge = 3 * time.Minute
	// Streams this host sends at once, to all its neighbours.
	maxStreams = 4
)

// Checks of a tunnel.
const (
	CheckPing      = "ping"
	CheckLoss      = "loss"      // ping loss over the long window
	CheckProbe     = "probe"     // the inbound direction, measured here
	CheckProbeOut  = "probe_out" // the outbound one, measured by the peer
	CheckErrors    = "errors"
	CheckHandshake = "handshake"
)

// Keeper checks all tunnels of the host.
type Keeper struct {
	cfg     *config.Config
	m       *metrics.Metrics
	limiter probe.Limiter
	tunnels []*tunnel
	birdErr string // the last error of bird, logged once
}

type tunnel struct {
	cfg    config.Tunnel
	labels []string
	m      *metrics.Metrics

	mu       sync.Mutex
	ep       *probe.Endpoint
	tracker  *counters.Tracker
	checks   map[string]*vote
	baseline ping.Baseline
	history  *ping.History

	// Penalty, used by the penalty loop only.
	own       holder // its own checks
	reason    string // the check that put the own penalty on
	penalized bool   // own or with its peer
}

// New prepares a keeper.
func New(cfg *config.Config, m *metrics.Metrics) *Keeper {
	k := &Keeper{cfg: cfg, m: m, limiter: probe.NewLimiter(maxStreams)}
	for _, tc := range cfg.Tunnels {
		t := &tunnel{
			cfg:     tc,
			labels:  []string{tc.Interface, tc.Peer, tc.Transport},
			m:       m,
			tracker: counters.NewTracker(config.Seconds(tc.Errors.WindowSeconds)),
			checks:  map[string]*vote{},
			history: ping.NewHistory(config.Seconds(tc.Ping.LongWindowSeconds)),
		}
		checks := []string{CheckPing, CheckLoss, CheckProbe, CheckProbeOut, CheckErrors}
		if tc.Wireguard {
			checks = append(checks, CheckHandshake)
		}
		for _, c := range checks {
			t.checks[c] = &vote{ok: true}
			m.CheckOK.WithLabelValues(t.with(c)...).Set(1)
		}
		m.TunnelOK.WithLabelValues(t.labels...).Set(1)
		m.TunnelInfo.WithLabelValues(t.with(tc.Protocol, tc.LocalAddress, tc.PeerAddress)...).Set(1)
		m.ProbeTarget.WithLabelValues(t.labels...).Set(tc.Probe.RateMbit * 1e6)
		m.Penalized.WithLabelValues(t.labels...).Set(0)
		m.PeerPenalized.WithLabelValues(t.labels...).Set(0)
		m.PenaltyHold.WithLabelValues(t.labels...).Set(cfg.Penalty.HoldSeconds)
		k.tunnels = append(k.tunnels, t)
	}
	return k
}

func (t *tunnel) with(extra ...string) []string {
	return append(append([]string{}, t.labels...), extra...)
}

// Run works until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	var wg sync.WaitGroup
	run := func(f func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f(ctx)
		}()
	}
	run(func(ctx context.Context) { k.m.Serve(ctx, k.cfg.MetricsListen) })
	run(k.pollBird)
	if k.cfg.Penalty.Enabled {
		run(k.penaltyLoop)
	}
	for _, t := range k.tunnels {
		run(func(ctx context.Context) { t.listen(ctx, k.cfg.Port, k.limiter) })
		run(t.pingLoop)
		run(t.counterLoop)
		run(t.probeLoop)
	}
	wg.Wait()
}

// vote passes a check unless 2 of its last 3 results failed.
type vote struct {
	last []bool
	ok   bool
	// passed: one result passed since the start. The penalty waits for it, so that a tunnel
	// that comes up after the keeper is not penalized.
	passed bool
}

func (v *vote) record(pass bool) {
	v.last = append(v.last, pass)
	if len(v.last) > 3 {
		v.last = v.last[1:]
	}
	fails := 0
	for _, p := range v.last {
		if !p {
			fails++
		}
	}
	v.ok = fails < 2
}

// result records a check result; once marks a check decided by one result.
func (t *tunnel) result(check string, pass, once bool, reason string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := t.checks[check]
	was := v.ok
	v.passed = v.passed || pass
	if once {
		v.last, v.ok = nil, pass
	} else {
		v.record(pass)
	}
	if v.ok != was {
		state := "fails"
		if v.ok {
			state, reason = "passes again", ""
		}
		log.Printf("%s (%s to %s): %s check %s %s", t.cfg.Interface, t.cfg.Transport, t.cfg.Peer, check, state, reason)
	}
	all := true
	for _, c := range t.checks {
		all = all && c.ok
	}
	t.m.CheckOK.WithLabelValues(t.with(check)...).Set(metrics.Bool(v.ok))
	t.m.TunnelOK.WithLabelValues(t.labels...).Set(metrics.Bool(all))
}

func (t *tunnel) listen(ctx context.Context, port int, limiter probe.Limiter) {
	local := netip.MustParseAddr(t.cfg.LocalAddress)
	peer := netip.MustParseAddr(t.cfg.PeerAddress)
	for {
		ep, err := probe.Listen(ctx, local, peer, port, limiter)
		if err == nil {
			ep.OnResult = t.outbound
			t.mu.Lock()
			t.ep = ep
			t.mu.Unlock()
			ep.Serve(ctx)
			return
		}
		log.Printf("%s: listen on %s:%d: %v", t.cfg.Interface, local, port, err)
		if !sleep(ctx, listenRetry) {
			return
		}
	}
}

// outbound takes the peer's measurement of a stream this host sent.
func (t *tunnel) outbound(req probe.Request, r probe.Result) {
	t.show("out", r)
	reason := judge(t.cfg.Probe, req, r)
	t.result(CheckProbeOut, reason == "", false, reason)
}

// judge tells why a probe result fails, or "".
func judge(c config.Probe, req probe.Request, res probe.Result) string {
	switch {
	case res.Loss*100 > c.MaxLossPercent:
		return fmt.Sprintf("probe loss %.1f%%", res.Loss*100)
	case res.RateBps < req.RateBps*c.MinRateRatio:
		return fmt.Sprintf("probe rate %.1f Mbit/s of %.1f", res.RateBps/1e6, req.RateBps/1e6)
	case res.DelayGrowth > time.Duration(c.MaxDelayGrowthMs*float64(time.Millisecond)):
		return fmt.Sprintf("probe delay grew by %v", res.DelayGrowth.Round(time.Millisecond))
	}
	return ""
}

func (t *tunnel) show(direction string, r probe.Result) {
	l := t.with(direction)
	t.m.ProbeRate.WithLabelValues(l...).Set(r.RateBps)
	t.m.ProbeLoss.WithLabelValues(l...).Set(r.Loss)
	t.m.ProbeDelayGrowth.WithLabelValues(l...).Set(r.DelayGrowth.Seconds())
	t.m.ProbeTimestamp.WithLabelValues(l...).Set(float64(time.Now().Unix()))
}

func (t *tunnel) pingLoop(ctx context.Context) {
	c := t.cfg.Ping
	interval, window := config.Seconds(c.IntervalSeconds), config.Seconds(c.WindowSeconds)
	maxGrowth := time.Duration(c.MaxRttGrowthMs * float64(time.Millisecond))
	for ctx.Err() == nil {
		s, err := ping.Window(ctx, t.cfg.LocalAddress, t.cfg.PeerAddress, interval, window)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			t.result(CheckPing, false, false, err.Error())
			sleep(ctx, window)
			continue
		}
		t.mu.Lock()
		t.baseline.Add(time.Now(), s.Min)
		base := t.baseline.Value()
		t.history.Add(time.Now(), s.Sent, s.Received)
		long, sent := t.history.Loss()
		failing := !t.checks[CheckLoss].ok
		t.mu.Unlock()
		t.judgeLongLoss(long, sent, failing)

		t.m.PingLoss.WithLabelValues(t.labels...).Set(s.Loss)
		for stat, v := range map[string]time.Duration{"min": s.Min, "avg": s.Avg, "max": s.Max, "baseline": base} {
			t.m.PingRtt.WithLabelValues(t.with(stat)...).Set(v.Seconds())
		}
		switch {
		case s.Loss*100 > c.MaxLossPercent:
			t.result(CheckPing, false, false, fmt.Sprintf("loss %.0f%%", s.Loss*100))
		case base > 0 && s.Loss < 1 && s.Avg-base > maxGrowth:
			t.result(CheckPing, false, false, fmt.Sprintf("RTT %v, usually %v", s.Avg.Round(time.Millisecond), base.Round(time.Millisecond)))
		default:
			t.result(CheckPing, true, false, "")
		}
	}
}

// judgeLongLoss decides the loss check once the history covers half of the long window. The
// check has two thresholds, so that a loss near one of them does not flap it.
func (t *tunnel) judgeLongLoss(loss float64, sent int, failing bool) {
	c := t.cfg.Ping
	t.m.PingLongLoss.WithLabelValues(t.labels...).Set(loss)
	if float64(sent) < c.LongWindowSeconds/c.IntervalSeconds/2 {
		return
	}
	limit := c.MaxLongLossPercent
	if failing {
		limit = c.RecoverLongLossPercent
	}
	over := config.Seconds(c.LongWindowSeconds)
	t.result(CheckLoss, loss*100 <= limit, true, fmt.Sprintf("loss %.1f%% over %v", loss*100, over))
}

func (t *tunnel) counterLoop(ctx context.Context) {
	tick := time.NewTicker(counterInterval)
	defer tick.Stop()
	for {
		t.sample(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (t *tunnel) sample(ctx context.Context) {
	s, ok := counters.Read(t.cfg.Interface, time.Now())
	if !ok {
		t.result(CheckErrors, false, true, "no interface")
		t.m.RxRate.WithLabelValues(t.labels...).Set(0)
	} else {
		t.mu.Lock()
		t.tracker.Add(s)
		rate, peak, growth := t.tracker.Rate(), t.tracker.Peak(), t.tracker.ErrorGrowth()
		t.mu.Unlock()
		t.m.RxRate.WithLabelValues(t.labels...).Set(rate)
		t.m.RxPeak.WithLabelValues(t.labels...).Set(peak)
		t.m.ErrorGrowth.WithLabelValues(t.labels...).Set(float64(growth))
		for name, v := range s.Values {
			t.m.Interface.WithLabelValues(t.with(name)...).Set(float64(v))
		}
		t.result(CheckErrors, growth <= t.cfg.Errors.Max, true, fmt.Sprintf("%d errors", growth))
	}

	if !t.cfg.Wireguard {
		return
	}
	at, err := wg.LatestHandshake(ctx, t.cfg.Interface)
	switch {
	case err != nil:
		t.m.HandshakeAge.WithLabelValues(t.labels...).Set(-1)
		t.result(CheckHandshake, false, true, err.Error())
	case at.IsZero():
		t.m.HandshakeAge.WithLabelValues(t.labels...).Set(-1)
		t.result(CheckHandshake, false, true, "no handshake")
	default:
		age := time.Since(at)
		t.m.HandshakeAge.WithLabelValues(t.labels...).Set(age.Seconds())
		t.result(CheckHandshake, age <= maxHandshakeAge, true, fmt.Sprintf("handshake %v ago", age.Round(time.Second)))
	}
}

func (t *tunnel) probeLoop(ctx context.Context) {
	c := t.cfg.Probe
	interval := config.Seconds(c.IntervalSeconds)
	req := probe.Request{RateBps: c.RateMbit * 1e6, Duration: config.Seconds(c.DurationSeconds), Size: c.PacketSize}
	runs := func(result string) { t.m.ProbeRuns.WithLabelValues(t.with(result)...).Inc() }
	lastErr := ""

	// Neighbours start at the same time after a deploy: spread the probes.
	if !sleep(ctx, rand.N(interval)) {
		return
	}
	for {
		next := interval + rand.N(interval)

		t.mu.Lock()
		ep, peak := t.ep, t.tracker.Peak()
		t.mu.Unlock()

		switch {
		case peak >= req.RateBps:
			// Traffic already showed the tunnel holds the rate.
			runs("proven")
			t.result(CheckProbe, true, false, "")
		case ep == nil:
			runs("error")
		default:
			t.mu.Lock()
			t.tracker.Exclude(time.Now().Add(req.Duration + 5*time.Second))
			t.mu.Unlock()
			res, err := ep.Probe(ctx, req)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				// The peer may run an older keeper or none: that says nothing about the tunnel.
				runs("error")
				if err.Error() != lastErr {
					log.Printf("%s: probe: %v", t.cfg.Interface, err)
				}
				lastErr = err.Error()
				break
			}
			lastErr = ""
			t.show("in", res)
			reason := judge(c, req, res)
			if reason == "" {
				runs("ok")
			} else {
				runs("fail")
				next = config.Seconds(c.RetrySeconds)
			}
			t.result(CheckProbe, reason == "", false, reason)
		}

		t.mu.Lock()
		t.tracker.Reset()
		t.mu.Unlock()
		if !sleep(ctx, next) {
			return
		}
	}
}

func (k *Keeper) pollBird(ctx context.Context) {
	var names []string
	for _, t := range k.tunnels {
		if t.cfg.Protocol != "" {
			names = append(names, t.cfg.Protocol)
		}
	}
	tick := time.NewTicker(birdInterval)
	defer tick.Stop()
	for {
		k.readBird(names)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (k *Keeper) readBird(names []string) {
	s, err := bird.Read(k.cfg.BirdSocket, names)
	k.m.BirdUp.Set(metrics.Bool(err == nil))
	if err != nil {
		if err.Error() != k.birdErr {
			log.Printf("bird: %v", err)
		}
		k.birdErr = err.Error()
		return
	}
	if k.birdErr != "" {
		log.Printf("bird: answers again")
		k.birdErr = ""
	}
	for _, t := range k.tunnels {
		b := s.Bfd[t.cfg.PeerAddress]
		k.m.BfdUp.WithLabelValues(t.labels...).Set(metrics.Bool(b.State))
		if t.cfg.Protocol == "" {
			continue
		}
		p := s.Protocols[t.cfg.Protocol]
		l := t.with(t.cfg.Protocol)
		k.m.BgpUp.WithLabelValues(l...).Set(metrics.Bool(p.Up))
		k.m.BgpEstablished.WithLabelValues(l...).Set(metrics.Bool(p.Established))
		k.m.BgpPrefixes.WithLabelValues(append(l, "imported")...).Set(float64(p.PrefixesImported))
		k.m.BgpPrefixes.WithLabelValues(append(l, "exported")...).Set(float64(p.PrefixesExported))
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
