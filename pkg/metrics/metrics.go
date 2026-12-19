// Package metrics defines the Prometheus metrics of the keeper.
//
// Every tunnel metric has the labels interface, peer and transport. direction is "in" for
// what this host received (its own measurement) and "out" for what it sent (the measurement
// the peer sent back).
package metrics

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const ns = "bird_rtt_keeper"

var tunnel = []string{"interface", "peer", "transport"}

func with(extra ...string) []string {
	return append(append([]string{}, tunnel...), extra...)
}

// Metrics of one keeper.
type Metrics struct {
	Registry *prometheus.Registry

	TunnelInfo *prometheus.GaugeVec
	TunnelOK   *prometheus.GaugeVec
	CheckOK    *prometheus.GaugeVec

	PingLoss     *prometheus.GaugeVec
	PingLongLoss *prometheus.GaugeVec
	PingRtt      *prometheus.GaugeVec

	ProbeTarget      *prometheus.GaugeVec
	ProbeRate        *prometheus.GaugeVec
	ProbeLoss        *prometheus.GaugeVec
	ProbeDelayGrowth *prometheus.GaugeVec
	ProbeTimestamp   *prometheus.GaugeVec
	ProbeRuns        *prometheus.CounterVec

	RxRate      *prometheus.GaugeVec
	RxPeak      *prometheus.GaugeVec
	ErrorGrowth *prometheus.GaugeVec
	Interface   *prometheus.GaugeVec

	HandshakeAge *prometheus.GaugeVec

	BgpUp          *prometheus.GaugeVec
	BgpEstablished *prometheus.GaugeVec
	BgpPrefixes    *prometheus.GaugeVec
	BfdUp          *prometheus.GaugeVec
	BirdUp         prometheus.Gauge

	Penalized      *prometheus.GaugeVec
	PeerPenalized  *prometheus.GaugeVec
	PenaltyHold    *prometheus.GaugeVec
	PenaltyUpdates *prometheus.CounterVec
}

// New registers the metrics.
func New(version string) *Metrics {
	r := prometheus.NewRegistry()
	f := func(name, help string, labels []string) *prometheus.GaugeVec {
		g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: name, Help: help}, labels)
		r.MustRegister(g)
		return g
	}
	m := &Metrics{
		Registry:   r,
		TunnelInfo: f("tunnel_info", "Tunnel being checked (always 1).", with("protocol", "local_address", "peer_address")),
		TunnelOK:   f("tunnel_ok", "All checks of the tunnel pass (1) or not (0).", tunnel),
		CheckOK:    f("check_ok", "A check passes (1) or not (0). check: ping, loss (ping loss over the long window), probe (inbound), probe_out (outbound, measured by the peer), errors, handshake.", with("check")),

		PingLoss:     f("ping_loss_ratio", "Ping loss over the last window, 0..1.", tunnel),
		PingLongLoss: f("ping_long_loss_ratio", "Ping loss over the long window (the loss check), 0..1.", tunnel),
		PingRtt:      f("ping_rtt_seconds", "Ping RTT over the last window. stat: min, avg, max, baseline (lowest over a day).", with("stat")),

		ProbeTarget:      f("probe_target_bits_per_second", "Rate the probe checks the tunnel holds.", tunnel),
		ProbeRate:        f("probe_rate_bits_per_second", "Rate the last probe delivered.", with("direction")),
		ProbeLoss:        f("probe_loss_ratio", "Loss of the last probe, 0..1.", with("direction")),
		ProbeDelayGrowth: f("probe_delay_growth_seconds", "How much the delay grew from the start to the end of the last probe.", with("direction")),
		ProbeTimestamp:   f("probe_timestamp_seconds", "Time of the last probe.", with("direction")),

		RxRate:      f("rx_bits_per_second", "Receive rate of the tunnel interface over the last 10 seconds.", tunnel),
		RxPeak:      f("rx_peak_bits_per_second", "Highest 10-second receive rate since the last probe decision.", tunnel),
		ErrorGrowth: f("interface_error_growth", "Errors of the tunnel interface within the error window.", tunnel),
		Interface:   f("interface_counter", "Statistics of the tunnel interface (monotonic until the interface is recreated). counter: rx_bytes, tx_errors, ...", with("counter")),

		HandshakeAge: f("wireguard_handshake_age_seconds", "Seconds since the latest WireGuard handshake, -1 if none.", tunnel),

		BgpUp:          f("bgp_up", "BGP protocol is up in bird (not disabled, not down).", with("protocol")),
		BgpEstablished: f("bgp_established", "BGP session is Established.", with("protocol")),
		BgpPrefixes:    f("bgp_prefixes", "Routes of the BGP session. direction: imported, exported.", with("protocol", "direction")),
		BfdUp:          f("bfd_up", "BFD session to the peer address is Up (0 also when it is missing).", tunnel),

		Penalized:     f("penalized", "The tunnel has a lower BGP preference because its checks fail (penalty on).", tunnel),
		PeerPenalized: f("peer_penalized", "The tunnel is penalized with the other tunnels to its peer: peer_share of them fail.", tunnel),
		PenaltyHold:   f("penalty_hold_seconds", "How long the penalty of the tunnel lasts after its checks pass again; grows when it flaps.", tunnel),
	}
	m.PenaltyUpdates = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "penalty_updates_total",
		Help: "Rewrites of the penalty file with a reload of bird. result: ok, error."}, []string{"result"})
	m.ProbeRuns = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "probe_runs_total",
		Help: "Probe decisions. result: ok, fail, error, proven (traffic showed the rate, no probe)."}, with("result"))
	m.BirdUp = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "bird_up", Help: "The last poll of bird succeeded."})
	build := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "build_info", Help: "Version of the keeper."}, []string{"version"})
	build.WithLabelValues(version).Set(1)
	r.MustRegister(m.ProbeRuns, m.PenaltyUpdates, m.BirdUp, build, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// Serve serves /metrics until ctx ends.
func (m *Metrics) Serve(ctx context.Context, listen string) {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{}))
	srv := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Printf("metrics: %v", err)
	}
}

// Bool is 1 or 0.
func Bool(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
