package keeper

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/identw/bird-rtt-keeper/pkg/config"
	"github.com/identw/bird-rtt-keeper/pkg/metrics"
)

func TestPenaltyFile(t *testing.T) {
	if got := penaltyFile(nil); !strings.Contains(got, "define backbone_penalized = [ 0.0.0.0 ];") {
		t.Errorf("empty: %q", got)
	}
	got := penaltyFile([]string{"10.0.0.3", "10.0.0.1", "10.0.0.3"})
	if !strings.Contains(got, "define backbone_penalized = [ 10.0.0.1, 10.0.0.3 ];") {
		t.Errorf("sorted and unique: %q", got)
	}
}

func TestWritePenaltyKeepsMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "penalty.conf")
	if err := os.WriteFile(path, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	// No bird: the file is written, the reload fails.
	if err := writePenalty(path, "new", filepath.Join(dir, "none.ctl")); err == nil {
		t.Error("no error without bird")
	}
	data, _ := os.ReadFile(path)
	st, _ := os.Stat(path)
	if string(data) != "new" || st.Mode().Perm() != 0o640 {
		t.Errorf("file %q mode %v", data, st.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".penalty-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestSendsBadly(t *testing.T) {
	tun := &tunnel{checks: map[string]*vote{CheckPing: {ok: true}, CheckProbe: {ok: false, passed: true}, CheckProbeOut: {ok: true, passed: true}}}
	if bad, _ := tun.sendsBadly(); bad {
		t.Error("the inbound probe penalized the outbound direction")
	}
	tun.checks[CheckProbeOut].ok = false
	if bad, check := tun.sendsBadly(); !bad || check != CheckProbeOut {
		t.Errorf("outbound probe: %v %q", bad, check)
	}
}

func TestNoPenaltyBeforeTheFirstPass(t *testing.T) {
	tun := &tunnel{
		cfg:    config.Tunnel{Interface: "wg0"},
		labels: []string{"wg0", "peer", "wg"},
		m:      metrics.New("test"),
		checks: map[string]*vote{CheckHandshake: {ok: true}},
	}
	// The interface is not there yet: the check fails at once, but has never passed.
	tun.result(CheckHandshake, false, true, "no interface")
	if bad, _ := tun.sendsBadly(); bad {
		t.Error("penalized before the check passed once")
	}
	tun.result(CheckHandshake, true, true, "")
	tun.result(CheckHandshake, false, true, "handshake 5m ago")
	if bad, check := tun.sendsBadly(); !bad || check != CheckHandshake {
		t.Errorf("after a pass: %v %q", bad, check)
	}
}

func testPenalty() config.Penalty {
	return config.Penalty{Enabled: true, HoldSeconds: 600, MaxHoldSeconds: 3600, FlapDecaySeconds: 3600, PeerShare: 0.5}
}

func TestHoldGrowsWithFlaps(t *testing.T) {
	p := testPenalty()
	var h holder
	now := time.Unix(1_800_000_000, 0)
	// Bad for a moment, then good: the first penalty lasts the base hold.
	if !h.update(now, true, p) || !h.on {
		t.Fatal("not penalized")
	}
	if h.update(now.Add(599*time.Second), false, p) {
		t.Fatal("lifted before the hold")
	}
	now = now.Add(600 * time.Second)
	if !h.update(now, false, p) || h.on {
		t.Fatal("not lifted after the hold")
	}
	// Bad again soon: about twice as long now.
	now = now.Add(time.Minute)
	h.update(now, true, p)
	if got := h.hold(now, p); got < 1100*time.Second || got > 1200*time.Second {
		t.Fatalf("second hold %v, want about 1200s", got)
	}
	// A tunnel that fails again a minute after each lift: the hold levels off at about
	// 36 minutes, where the flap count decays as fast as it grows.
	for range 20 {
		now = now.Add(h.hold(now, p) + time.Second)
		h.update(now, false, p)
		now = now.Add(time.Minute)
		h.update(now, true, p)
	}
	if got := h.hold(now, p); got < 30*time.Minute || got > 40*time.Minute {
		t.Fatalf("steady hold %v, want about 36m", got)
	}
	// The hold never passes the maximum.
	capped := p
	capped.MaxHoldSeconds = 1800
	if got := h.hold(now, capped); got != 30*time.Minute {
		t.Fatalf("hold %v, want the maximum", got)
	}
	// A day without problems: the base hold again.
	if got := h.hold(now.Add(24*time.Hour), p); got != 600*time.Second {
		t.Fatalf("hold after a quiet day %v", got)
	}
}

func newTestKeeper(peers map[string]int) (*Keeper, map[string][]*tunnel) {
	cfg := &config.Config{Penalty: testPenalty()}
	n := 0
	for _, name := range slices.Sorted(maps.Keys(peers)) {
		for i := range peers[name] {
			n++
			cfg.Tunnels = append(cfg.Tunnels, config.Tunnel{
				Interface: fmt.Sprintf("t%d_%s", i, name), Peer: name, Transport: fmt.Sprint(i),
				Protocol: fmt.Sprintf("bgp%d", n), PeerAddress: fmt.Sprintf("10.0.0.%d", n),
				Ping: config.Ping{IntervalSeconds: 1, WindowSeconds: 30, LongWindowSeconds: 600},
			})
		}
	}
	k := New(cfg, metrics.New("test"))
	byPeer := map[string][]*tunnel{}
	for _, t := range k.tunnels {
		for _, v := range t.checks {
			v.passed = true
		}
		byPeer[t.cfg.Peer] = append(byPeer[t.cfg.Peer], t)
	}
	return k, byPeer
}

func TestPeerPenalty(t *testing.T) {
	k, by := newTestKeeper(map[string]int{"sick": 4, "fine": 4})
	peers := k.peers()
	now := time.Unix(1_800_000_000, 0)

	// One tunnel of four: only that one.
	by["sick"][0].checks[CheckPing].ok = false
	if got := k.penalize(now, peers); len(got) != 1 {
		t.Fatalf("one failing tunnel: %v", got)
	}
	// Two of four, the other recovered but still on hold: the whole peer.
	by["sick"][0].checks[CheckPing].ok = true
	by["sick"][1].checks[CheckLoss].ok = false
	now = now.Add(time.Minute)
	if got := k.penalize(now, peers); len(got) != 4 {
		t.Fatalf("half the tunnels: %v, want all 4 of the peer", got)
	}
	for _, tun := range by["fine"] {
		if tun.penalized {
			t.Fatalf("%s of another peer penalized", tun.cfg.Interface)
		}
	}
	// All good again. Both tunnels keep their own penalties for 10 minutes after their last
	// failure; the peer's cause ends with the first of them (9 minutes from now), and the peer
	// lifts its 10-minute hold after that: about 19 minutes.
	by["sick"][1].checks[CheckLoss].ok = true
	lifted := time.Duration(0)
	for d := 5 * time.Second; d <= time.Hour; d += 5 * time.Second {
		if got := k.penalize(now.Add(d), peers); len(got) == 0 {
			lifted = d
			break
		}
	}
	if lifted < 18*time.Minute || lifted > 20*time.Minute {
		t.Fatalf("peer lifted after %v, want about 19m", lifted)
	}
}

func TestPeerShareAboveOneTurnsItOff(t *testing.T) {
	k, by := newTestKeeper(map[string]int{"sick": 2})
	k.cfg.Penalty.PeerShare = 2
	by["sick"][0].checks[CheckPing].ok = false
	if got := k.penalize(time.Unix(1_800_000_000, 0), k.peers()); len(got) != 1 {
		t.Fatalf("penalized %v", got)
	}
}

func TestLossCheckWaitsForPingNotForItself(t *testing.T) {
	tun := &tunnel{checks: map[string]*vote{CheckPing: {ok: true}, CheckLoss: {ok: false}}}
	if bad, _ := tun.sendsBadly(); bad {
		t.Error("penalized before ping passed once")
	}
	// A tunnel losing 3 % from the start: ping passes, the loss check never did.
	tun.checks[CheckPing].passed = true
	if bad, check := tun.sendsBadly(); !bad || check != CheckLoss {
		t.Errorf("constant loss: %v %q", bad, check)
	}
}

func TestLongLossHysteresis(t *testing.T) {
	k, by := newTestKeeper(map[string]int{"p": 1})
	_ = k
	tun := by["p"][0]
	tun.cfg.Ping.MaxLongLossPercent, tun.cfg.Ping.RecoverLongLossPercent = 1, 0.5
	ok := func() bool { return tun.checks[CheckLoss].ok }

	tun.judgeLongLoss(0.02, 100, !ok()) // too few packets: no decision
	if !ok() {
		t.Fatal("decided on 100 packets")
	}
	tun.judgeLongLoss(0.012, 600, !ok())
	if ok() {
		t.Fatal("1.2 % passed")
	}
	tun.judgeLongLoss(0.008, 600, !ok()) // under the limit, over the recovery threshold
	if ok() {
		t.Fatal("recovered at 0.8 %")
	}
	tun.judgeLongLoss(0.004, 600, !ok())
	if !ok() {
		t.Fatal("not recovered at 0.4 %")
	}
	tun.judgeLongLoss(0.008, 600, !ok())
	if !ok() {
		t.Fatal("0.8 % failed a passing check")
	}
}
