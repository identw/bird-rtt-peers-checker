package keeper

import (
	"context"
	"fmt"
	"log"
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
// come up after the keeper (at boot, before the tunnel is configured).
func (t *tunnel) sendsBadly() (bool, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range []string{CheckPing, CheckErrors, CheckHandshake, CheckProbeOut} {
		if v, ok := t.checks[c]; ok && !v.ok && v.passed {
			return true, c
		}
	}
	return false, ""
}

// penaltyLoop keeps the penalty file of bird in step with the checks.
func (k *Keeper) penaltyLoop(ctx context.Context) {
	p := k.cfg.Penalty
	hold := config.Seconds(p.HoldSeconds)
	written := ""
	if data, err := os.ReadFile(p.File); err == nil {
		written = string(data)
	}
	lastErr := ""
	tick := time.NewTicker(penaltyInterval)
	defer tick.Stop()
	for {
		now := time.Now()
		var peers []string
		for _, t := range k.tunnels {
			if t.cfg.Protocol == "" {
				continue
			}
			bad, check := t.sendsBadly()
			if bad {
				t.lastBad = now
			}
			on := bad || (!t.lastBad.IsZero() && now.Sub(t.lastBad) < hold)
			if on != t.penalized {
				switch {
				case on:
					log.Printf("%s (%s to %s): penalized, %s check fails", t.cfg.Interface, t.cfg.Transport, t.cfg.Peer, check)
				default:
					log.Printf("%s (%s to %s): penalty lifted", t.cfg.Interface, t.cfg.Transport, t.cfg.Peer)
				}
				t.penalized = on
			}
			k.m.Penalized.WithLabelValues(t.labels...).Set(metrics.Bool(on))
			if on {
				peers = append(peers, t.cfg.PeerAddress)
			}
		}
		want := penaltyFile(peers)
		if want != written {
			err := writePenalty(p.File, want, k.cfg.BirdSocket)
			if err == nil {
				written = want
				lastErr = ""
				log.Printf("penalty: bird reloaded with %d penalized tunnels", len(peers))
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
