package keeper

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/identw/bird-rtt-keeper/pkg/bird"
	"github.com/identw/bird-rtt-keeper/pkg/config"
	"github.com/identw/bird-rtt-keeper/pkg/metrics"
)

const penaltyInterval = 5 * time.Second

// penaltySet is the name of the set the import filters of bird check.
const penaltySet = "backbone_penalized"

// sendsBadly tells whether this host should send less over the tunnel. The probe of the
// inbound direction does not count: the peer judges that one and penalizes it on its side.
// A check that has not passed once since the start does not count either: the interface may
// come up after the keeper (at boot, before the tunnel is configured). The loss check waits
// for ping instead: a tunnel that loses 3 % from the start never passes it, but it is up.
func (t *tunnel) sendsBadly() (bool, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range []string{CheckPing, CheckLoss, CheckErrors, CheckHandshake, CheckProbeOut} {
		v, ok := t.checks[c]
		if !ok || v.ok {
			continue
		}
		up := v.passed
		if c == CheckLoss {
			up = t.checks[CheckPing] != nil && t.checks[CheckPing].passed
		}
		if up {
			return true, c
		}
	}
	return false, ""
}

// holder is a penalty that stays on while its cause lasts and for a hold after. Each time it
// comes on, the flap count grows by one and the hold doubles with it; the count halves every
// flap decay, so a tunnel that stays good gets the short hold back.
type holder struct {
	on      bool
	lastBad time.Time
	flaps   float64
	flapsAt time.Time
}

func (h *holder) count(now time.Time, p config.Penalty) float64 {
	if h.flapsAt.IsZero() {
		return 0
	}
	return h.flaps * math.Exp2(-now.Sub(h.flapsAt).Seconds()/p.FlapDecaySeconds)
}

// hold is how long the penalty lasts after its cause is gone.
func (h *holder) hold(now time.Time, p config.Penalty) time.Duration {
	n := max(h.count(now, p), 1)
	return config.Seconds(min(p.HoldSeconds*math.Exp2(n-1), p.MaxHoldSeconds))
}

// update takes whether the cause is there now and tells whether the penalty changed.
func (h *holder) update(now time.Time, bad bool, p config.Penalty) bool {
	if bad {
		h.lastBad = now
	}
	on := bad || (!h.lastBad.IsZero() && now.Sub(h.lastBad) < h.hold(now, p))
	if on == h.on {
		return false
	}
	if on {
		h.flaps, h.flapsAt = h.count(now, p)+1, now
	}
	h.on = on
	return true
}

// peer is the penalty of all tunnels to one neighbour.
type peer struct {
	name    string
	tunnels []*tunnel
	holder
}

// peers groups the tunnels with a BGP session by neighbour, in the order of the config.
func (k *Keeper) peers() []*peer {
	var list []*peer
	byName := map[string]*peer{}
	for _, t := range k.tunnels {
		if t.cfg.Protocol == "" {
			continue
		}
		p := byName[t.cfg.Peer]
		if p == nil {
			p = &peer{name: t.cfg.Peer}
			byName[t.cfg.Peer] = p
			list = append(list, p)
		}
		p.tunnels = append(p.tunnels, t)
	}
	return list
}

// penalize updates the penalties and returns the peer addresses of the penalized tunnels.
// A tunnel is penalized for its own checks, or with its peer: when peer_share of the tunnels
// to a neighbour are penalized on their own, the neighbour (its host, its uplink) is the
// problem, and leaving its other tunnels in the best paths only moves the traffic among them.
func (k *Keeper) penalize(now time.Time, peers []*peer) []string {
	p := k.cfg.Penalty
	var addrs []string
	for _, pr := range peers {
		own := 0
		for _, t := range pr.tunnels {
			bad, check := t.sendsBadly()
			if bad {
				t.reason = check
			}
			t.own.update(now, bad, p)
			if t.own.on {
				own++
			}
		}
		n := len(pr.tunnels)
		if pr.update(now, n > 1 && float64(own) >= p.PeerShare*float64(n), p) {
			if pr.on {
				log.Printf("%s: %d of %d tunnels penalized, penalizing all of them", pr.name, own, n)
			} else {
				log.Printf("%s: penalty of the peer lifted", pr.name)
			}
		}
		for _, t := range pr.tunnels {
			on := t.own.on || pr.on
			if on != t.penalized {
				switch {
				case t.own.on:
					log.Printf("%s (%s to %s): penalized, %s check fails", t.cfg.Interface, t.cfg.Transport, t.cfg.Peer, t.reason)
				case on:
					log.Printf("%s (%s to %s): penalized with its peer", t.cfg.Interface, t.cfg.Transport, t.cfg.Peer)
				default:
					log.Printf("%s (%s to %s): penalty lifted", t.cfg.Interface, t.cfg.Transport, t.cfg.Peer)
				}
				t.penalized = on
			}
			k.m.Penalized.WithLabelValues(t.labels...).Set(metrics.Bool(on))
			k.m.PeerPenalized.WithLabelValues(t.labels...).Set(metrics.Bool(pr.on))
			k.m.PenaltyHold.WithLabelValues(t.labels...).Set(t.own.hold(now, p).Seconds())
			if on {
				addrs = append(addrs, t.cfg.PeerAddress)
			}
		}
	}
	return addrs
}

// penaltyLoop keeps the penalty file of bird in step with the checks.
func (k *Keeper) penaltyLoop(ctx context.Context) {
	p := k.cfg.Penalty
	peers := k.peers()
	written := ""
	if data, err := os.ReadFile(p.File); err == nil {
		written = string(data)
	}
	lastErr := ""
	tick := time.NewTicker(penaltyInterval)
	defer tick.Stop()
	for {
		addrs := k.penalize(time.Now(), peers)
		want := penaltyFile(addrs)
		if want != written {
			err := writePenalty(p.File, want, k.cfg.BirdSocket)
			if err == nil {
				written = want
				lastErr = ""
				log.Printf("penalty: bird reloaded with %d penalized tunnels", len(addrs))
			} else if err.Error() != lastErr {
				lastErr = err.Error()
				log.Printf("penalty: %v", err)
			}
			k.m.PenaltyUpdates.WithLabelValues(map[bool]string{true: "ok", false: "error"}[err == nil]).Inc()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// penaltyFile is the bird file with the peer addresses of the penalized tunnels. It is a set
// of addresses, not of prefixes: `from ~ <prefix set>` passes the syntax check of bird but
// fails on every route (and rejects it). A set cannot be empty: an address no route comes
// from stands for none.
func penaltyFile(peers []string) string {
	addrs := []string{"0.0.0.0"}
	if len(peers) > 0 {
		addrs = slices.Compact(slices.Sorted(slices.Values(peers)))
	}
	return fmt.Sprintf("# Managed by bird-rtt-peers-checker: peers of the tunnels whose checks fail.\ndefine %s = [ %s ];\n",
		penaltySet, strings.Join(addrs, ", "))
}

// writePenalty replaces the file at once and makes bird read it.
func writePenalty(path, content, socket string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".penalty-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// bird reads the file as the group bird; keep the mode and owner of the old one.
	if st, err := os.Stat(path); err == nil {
		_ = os.Chmod(tmp.Name(), st.Mode().Perm())
		if uid, gid, ok := owner(st); ok {
			_ = os.Chown(tmp.Name(), uid, gid)
		}
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return bird.Configure(socket)
}
