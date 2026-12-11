package main

import (
	"testing"
	"time"
)

func TestHealthRoundsRequireNewProbeResults(t *testing.T) {
	start := time.Unix(1000, 0)
	hp := HealthPeer{EnabledPeer: true, HasBfd: true, BfdSessionUp: true}
	hp.BgpPeer.Established = true
	hp.resetHealthRounds(start)

	hp.IcmpHistory.Record(true)
	hp.IcmpLastCheck = start.Add(time.Second)
	hp.observeHealthRound(start.Add(2*time.Second), true, true, 2)
	if hp.healthRounds != 0 {
		t.Fatal("counted a round before the first TCP result")
	}

	hp.TcpLastCheck = start.Add(3 * time.Second)
	hp.TcpActualAlive = true
	hp.observeHealthRound(start.Add(4*time.Second), true, true, 2)
	hp.IcmpLastCheck = start.Add(5 * time.Second)
	hp.observeHealthRound(start.Add(6*time.Second), true, true, 2)
	if hp.healthRounds != 1 {
		t.Fatalf("got %d rounds, want 1 after polling with the same TCP result", hp.healthRounds)
	}

	hp.TcpLastCheck = start.Add(7 * time.Second)
	hp.observeHealthRound(start.Add(8*time.Second), true, true, 2)
	if hp.healthRounds != 2 {
		t.Fatal("fresh ICMP and TCP results should complete the second round")
	}

	hp.resetHealthRounds(start.Add(9 * time.Second))
	hp.IcmpLastCheck = start.Add(10 * time.Second)
	hp.observeHealthRound(start.Add(11*time.Second), true, true, 2)
	if hp.healthRounds != 0 {
		t.Fatal("reused a TCP result from before the reset")
	}
}

func TestHealthRoundsRequireHealthyBirdSessions(t *testing.T) {
	tests := []struct {
		name      string
		change    func(*HealthPeer)
		bfdReadOK bool
	}{
		{"BGP not established", func(hp *HealthPeer) { hp.BgpPeer.Established = false }, true},
		{"BFD missing", func(hp *HealthPeer) { hp.HasBfd = false }, true},
		{"BFD down", func(hp *HealthPeer) { hp.BfdSessionUp = false }, true},
		{"BFD read failed", func(*HealthPeer) {}, false},
		{"keeper disabled", func(hp *HealthPeer) { hp.EnabledPeer = false }, true},
	}
	now := time.Unix(1000, 0)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hp := HealthPeer{EnabledPeer: true, HasBfd: true, BfdSessionUp: true}
			hp.BgpPeer.Established = true
			hp.IcmpHistory.Record(true)
			hp.IcmpLastCheck = now
			hp.observeHealthRound(now.Add(time.Second), true, false, 1)
			if hp.healthRounds != 1 {
				t.Fatal("healthy peer with TCP disabled should pass the round")
			}

			tt.change(&hp)
			hp.observeHealthRound(now.Add(2*time.Second), tt.bfdReadOK, false, 1)
			if hp.healthRounds != 0 {
				t.Fatal("unhealthy BIRD observation should reset the streak")
			}
		})
	}
}
