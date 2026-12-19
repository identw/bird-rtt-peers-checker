package config

import (
	"strings"
	"testing"
)

const minimal = `{"tunnels":[{"interface":"wg-host-b","peer":"host-b","transport":"wg",
  "protocol":"peer_b_wg","local_address":"10.0.0.10","peer_address":"10.0.0.11",
  "wireguard":true,"mtu":1360}]}`

func TestDefaults(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != DefaultPort || c.MetricsListen != DefaultMetricsListen || c.BirdSocket != DefaultBirdSocket {
		t.Fatalf("defaults %+v", c)
	}
	if p := c.Penalty; p.Enabled || p.File != DefaultPenaltyFile || p.HoldSeconds != 600 ||
		p.MaxHoldSeconds != 3600 || p.FlapDecaySeconds != 3600 || p.PeerShare != 0.5 {
		t.Fatalf("penalty defaults %+v", c.Penalty)
	}
	tun := c.Tunnels[0]
	if tun.Probe.RateMbit != 20 || tun.Probe.DurationSeconds != 3 || tun.Probe.IntervalSeconds != 300 {
		t.Fatalf("probe defaults %+v", tun.Probe)
	}
	if tun.Probe.PacketSize != 1360-28 {
		t.Fatalf("packet size %d, want the MTU without IP and UDP headers", tun.Probe.PacketSize)
	}
	if g := tun.Ping; g.LongWindowSeconds != 600 || g.MaxLongLossPercent != 1 || g.RecoverLongLossPercent != 0.5 {
		t.Fatalf("long loss defaults %+v", g)
	}
	if tun.Ping.WindowSeconds != 30 || tun.Ping.MaxRttGrowthMs != 50 || tun.Errors.Max != 10 {
		t.Fatalf("ping and errors defaults %+v %+v", tun.Ping, tun.Errors)
	}
}

func TestExplicitValuesStay(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(minimal, `"mtu":1360`, `"mtu":1360,"probe":{"rate_mbit":10,"packet_size":1000}`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Tunnels[0].Probe; p.RateMbit != 10 || p.PacketSize != 1000 {
		t.Fatalf("probe %+v", p)
	}
}

func TestRejects(t *testing.T) {
	for name, cfg := range map[string]string{
		"not json":     `{`,
		"no peer":      `{"tunnels":[{"interface":"a","local_address":"10.0.0.1","peer_address":"10.0.0.2"}]}`,
		"bad address":  strings.Replace(minimal, "10.0.0.11", "host-b", 1),
		"ipv6":         strings.Replace(minimal, "10.0.0.11", "fd00::1", 1),
		"too fast":     strings.Replace(minimal, `"mtu":1360`, `"probe":{"rate_mbit":1000}`, 1),
		"tiny packets": strings.Replace(minimal, `"mtu":1360`, `"probe":{"packet_size":10}`, 1),
		"short ping":   strings.Replace(minimal, `"mtu":1360`, `"ping":{"window_seconds":2}`, 1),
		"twice":        strings.Replace(minimal, `]}`, `,`+minimal[12:len(minimal)-2]+`]}`, 1),
		"port":         strings.Replace(minimal, `{"tunnels"`, `{"port":70000,"tunnels"`, 1),
		"max hold":     strings.Replace(minimal, `{"tunnels"`, `{"penalty":{"hold_seconds":600,"max_hold_seconds":60},"tunnels"`, 1),
		"long window":  strings.Replace(minimal, `"mtu":1360`, `"ping":{"long_window_seconds":10}`, 1),
		"recover":      strings.Replace(minimal, `"mtu":1360`, `"ping":{"max_long_loss_percent":1,"recover_long_loss_percent":2}`, 1),
		"penalty file": strings.Replace(minimal, `{"tunnels"`, `{"penalty":{"enabled":true,"file":"penalty.conf"},"tunnels"`, 1),
	} {
		if _, err := Parse([]byte(cfg)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTheSameTunnelTwiceIsValidJSON(t *testing.T) {
	_, err := Parse([]byte(strings.Replace(minimal, `]}`, `,`+minimal[12:len(minimal)-2]+`]}`, 1)))
	if err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("err = %v", err)
	}
}

func TestLongHoldRaisesTheMaximum(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(minimal, `{"tunnels"`, `{"penalty":{"hold_seconds":7200},"tunnels"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if c.Penalty.MaxHoldSeconds != 7200 {
		t.Fatalf("max hold %v", c.Penalty.MaxHoldSeconds)
	}
}
