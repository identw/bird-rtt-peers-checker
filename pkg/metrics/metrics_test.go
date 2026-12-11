package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func TestHostAliveFromChecks(t *testing.T) {
	tests := []struct {
		name            string
		icmpAlive       bool
		tcpActualAlive  bool
		tcpCheckEnabled bool
		tcpCheckEnforce bool
		want            bool
	}{
		{name: "icmp only", icmpAlive: true, want: true},
		{name: "icmp fail", icmpAlive: false, want: false},
		{
			name:            "tcp enforced both ok",
			icmpAlive:       true,
			tcpActualAlive:  true,
			tcpCheckEnabled: true,
			tcpCheckEnforce: true,
			want:            true,
		},
		{
			name:            "tcp enforced tcp fail",
			icmpAlive:       true,
			tcpActualAlive:  false,
			tcpCheckEnabled: true,
			tcpCheckEnforce: true,
			want:            false,
		},
		{
			name:            "tcp enabled not enforced ignores tcp",
			icmpAlive:       true,
			tcpActualAlive:  false,
			tcpCheckEnabled: true,
			tcpCheckEnforce: false,
			want:            true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := hostAliveFromChecks(
				tt.icmpAlive,
				tt.tcpActualAlive,
				tt.tcpCheckEnabled,
				tt.tcpCheckEnforce,
			)
			if got != tt.want {
				t.Fatalf("hostAliveFromChecks() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBoolToFloat(t *testing.T) {
	if boolToFloat(true) != 1 {
		t.Fatal("expected 1 for true")
	}
	if boolToFloat(false) != 0 {
		t.Fatal("expected 0 for false")
	}
}

func TestPeerHealthyMetric(t *testing.T) {
	registry := prometheus.NewRegistry()
	previousRegisterer := prometheus.DefaultRegisterer
	prometheus.DefaultRegisterer = registry
	t.Cleanup(func() { prometheus.DefaultRegisterer = previousRegisterer })
	exporter := New(DefaultListenAddr)
	peer := PeerSnapshot{Name: "peer1", IP: "192.0.2.1"}

	check := func(want float64, wantPresent bool) {
		t.Helper()
		families, err := registry.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, family := range families {
			if family.GetName() != "bird_rtt_keeper_peer_healthy" {
				continue
			}
			for _, metric := range family.Metric {
				if !wantPresent || metric.GetGauge().GetValue() != want {
					t.Fatalf("unexpected peer health sample: %v", metric)
				}
				return
			}
		}
		if wantPresent {
			t.Fatal("peer health sample missing")
		}
	}

	exporter.UpdatePeer(peer)
	check(0, true)
	peer.PeerHealthy = true
	exporter.UpdatePeer(peer)
	check(1, true)
	exporter.RemovePeer(peer.Name, peer.IP)
	check(0, false)
}
