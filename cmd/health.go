package main

import "time"

func (hp *HealthPeer) resetHealthRounds(at time.Time) {
	hp.healthRounds = 0
	if at.After(hp.healthRoundStart) {
		hp.healthRoundStart = at
	}
}

// observeHealthRound runs on a BIRD poll. Each round consumes fresh results
// from all enabled probes, so repeated BIRD polls cannot reuse a TCP result.
func (hp *HealthPeer) observeHealthRound(at time.Time, bfdReadOK, tcpEnabled bool, requiredRounds int) {
	if !hp.EnabledPeer || !hp.BgpPeer.Established || !bfdReadOK || !hp.HasBfd || !hp.BfdSessionUp {
		hp.resetHealthRounds(at)
		return
	}
	if !hp.IcmpLastCheck.After(hp.healthRoundStart) || !hp.IcmpHistory.LastCheckAlive() {
		return
	}
	if tcpEnabled && (!hp.TcpLastCheck.After(hp.healthRoundStart) || !hp.TcpActualAlive) {
		return
	}

	hp.healthRoundStart = at
	if hp.healthRounds < requiredRounds {
		hp.healthRounds++
	}
}
