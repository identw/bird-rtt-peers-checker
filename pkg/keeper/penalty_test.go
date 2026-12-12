package keeper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
