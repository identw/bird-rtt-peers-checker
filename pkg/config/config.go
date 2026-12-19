// Package config reads the keeper configuration: the tunnels of the host and their thresholds.
package config

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

const (
	DefaultPort          = 32486
	DefaultMetricsListen = "127.0.0.1:9574"
	DefaultBirdSocket    = "/run/bird/bird.ctl"
	DefaultPenaltyFile   = "/etc/bird/backbone-penalty.conf"

	// IPv4 and UDP headers in front of a probe packet inside the tunnel.
	udpOverhead = 28
	// Probe packet size when the tunnel MTU is unknown.
	defaultPacketSize = 1200
)

// Config is the whole file.
type Config struct {
	Port          int      `json:"port"`
	MetricsListen string   `json:"metrics_listen"`
	BirdSocket    string   `json:"bird_socket"`
	Penalty       Penalty  `json:"penalty"`
	Tunnels       []Tunnel `json:"tunnels"`
}

// Penalty lowers the BGP preference of tunnels whose checks fail instead of leaving them as
// they are. The keeper writes the peer addresses of such tunnels into File as the bird set
// backbone_penalized and reloads bird; the import filters of bird use the set.
type Penalty struct {
	Enabled bool   `json:"enabled"`
	File    string `json:"file"`
	// A tunnel stays penalized this long after its checks pass again, so that it does not flap.
	HoldSeconds float64 `json:"hold_seconds"`
	// Every penalty that comes soon after the last one doubles the hold, up to this.
	MaxHoldSeconds float64 `json:"max_hold_seconds"`
	// Half-life of the flap count that doubles the hold.
	FlapDecaySeconds float64 `json:"flap_decay_seconds"`
	// When this share of the tunnels to a peer is penalized, all of them are: the peer is the
	// problem, not one transport. Above 1 turns it off.
	PeerShare float64 `json:"peer_share"`
}

// Tunnel is one link to a neighbour: an interface with a /31 and, usually, a BGP session over it.
type Tunnel struct {
	Interface    string `json:"interface"`
	Peer         string `json:"peer"`
	Transport    string `json:"transport"`
	Protocol     string `json:"protocol"` // BGP protocol in bird, empty without a session
	LocalAddress string `json:"local_address"`
	PeerAddress  string `json:"peer_address"`
	Wireguard    bool   `json:"wireguard"`
	MTU          int    `json:"mtu"`
	Probe        Probe  `json:"probe"`
	Ping         Ping   `json:"ping"`
	Errors       Errors `json:"errors"`
}

// Probe is the UDP stream that checks the tunnel holds a rate.
type Probe struct {
	RateMbit         float64 `json:"rate_mbit"`
	DurationSeconds  float64 `json:"duration_seconds"`
	IntervalSeconds  float64 `json:"interval_seconds"` // a run every interval..2*interval
	RetrySeconds     float64 `json:"retry_seconds"`    // after a failure
	MaxLossPercent   float64 `json:"max_loss_percent"`
	MinRateRatio     float64 `json:"min_rate_ratio"`
	MaxDelayGrowthMs float64 `json:"max_delay_growth_ms"`
	PacketSize       int     `json:"packet_size"`
}

// Ping checks loss and latency without load.
type Ping struct {
	IntervalSeconds float64 `json:"interval_seconds"`
	WindowSeconds   float64 `json:"window_seconds"`
	MaxLossPercent  float64 `json:"max_loss_percent"`
	MaxRttGrowthMs  float64 `json:"max_rtt_growth_ms"`
	// The loss check: loss over a long window, low enough to matter for TCP. It fails above
	// max_long_loss_percent and passes again only below recover_long_loss_percent.
	LongWindowSeconds      float64 `json:"long_window_seconds"`
	MaxLongLossPercent     float64 `json:"max_long_loss_percent"`
	RecoverLongLossPercent float64 `json:"recover_long_loss_percent"`
}

// Errors are the error counters of the tunnel interface.
type Errors struct {
	WindowSeconds float64 `json:"window_seconds"`
	Max           uint64  `json:"max"` // more errors than this within the window is a failure
}

// Load reads, completes with defaults and validates a config file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse completes with defaults and validates a config.
func Parse(data []byte) (*Config, error) {
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	c.defaults()
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) defaults() {
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	if c.MetricsListen == "" {
		c.MetricsListen = DefaultMetricsListen
	}
	if c.BirdSocket == "" {
		c.BirdSocket = DefaultBirdSocket
	}
	if c.Penalty.File == "" {
		c.Penalty.File = DefaultPenaltyFile
	}
	setDefault(&c.Penalty.HoldSeconds, 600)
	setDefault(&c.Penalty.MaxHoldSeconds, max(3600, c.Penalty.HoldSeconds))
	setDefault(&c.Penalty.FlapDecaySeconds, 3600)
	setDefault(&c.Penalty.PeerShare, 0.5)
	for i := range c.Tunnels {
		t := &c.Tunnels[i]
		p := &t.Probe
		setDefault(&p.RateMbit, 20)
		setDefault(&p.DurationSeconds, 3)
		setDefault(&p.IntervalSeconds, 300)
		setDefault(&p.RetrySeconds, 60)
		setDefault(&p.MaxLossPercent, 5)
		setDefault(&p.MinRateRatio, 0.8)
		setDefault(&p.MaxDelayGrowthMs, 50)
		if p.PacketSize == 0 {
			p.PacketSize = defaultPacketSize
			if t.MTU > udpOverhead+HeaderSize {
				p.PacketSize = t.MTU - udpOverhead
			}
		}
		g := &t.Ping
		setDefault(&g.IntervalSeconds, 1)
		setDefault(&g.WindowSeconds, 30)
		setDefault(&g.MaxLossPercent, 5)
		setDefault(&g.MaxRttGrowthMs, 50)
		setDefault(&g.LongWindowSeconds, 600)
		setDefault(&g.MaxLongLossPercent, 1)
		setDefault(&g.RecoverLongLossPercent, g.MaxLongLossPercent/2)
		setDefault(&t.Errors.WindowSeconds, 300)
		if t.Errors.Max == 0 {
			t.Errors.Max = 10
		}
	}
}

// HeaderSize is the probe packet header; a packet is never smaller.
const HeaderSize = 24

func (c *Config) validate() error {
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("port %d is out of range", c.Port)
	}
	p := c.Penalty
	if !filepath.IsAbs(p.File) || p.HoldSeconds < 0 {
		return fmt.Errorf("penalty: file must be an absolute path and hold_seconds not negative")
	}
	if p.MaxHoldSeconds < p.HoldSeconds || p.FlapDecaySeconds < 0 || p.PeerShare < 0 {
		return fmt.Errorf("penalty: max_hold_seconds below hold_seconds, or a negative value")
	}
	seen := map[string]bool{}
	for _, t := range c.Tunnels {
		if t.Interface == "" || t.Peer == "" {
			return fmt.Errorf("tunnel %+v: interface and peer are required", t)
		}
		if seen[t.Interface] {
			return fmt.Errorf("tunnel %s is listed twice", t.Interface)
		}
		seen[t.Interface] = true
		for _, a := range []string{t.LocalAddress, t.PeerAddress} {
			addr, err := netip.ParseAddr(a)
			if err != nil || !addr.Is4() {
				return fmt.Errorf("tunnel %s: %q is not an IPv4 address", t.Interface, a)
			}
		}
		if seen["addr "+t.LocalAddress] {
			return fmt.Errorf("tunnel %s: local address %s is used twice", t.Interface, t.LocalAddress)
		}
		seen["addr "+t.LocalAddress] = true
		if t.Probe.PacketSize < HeaderSize || t.Probe.PacketSize > 9000 {
			return fmt.Errorf("tunnel %s: packet size %d is out of range", t.Interface, t.Probe.PacketSize)
		}
		if t.Probe.DurationSeconds > MaxProbeDuration.Seconds() || t.Probe.RateMbit > MaxProbeRateMbit {
			return fmt.Errorf("tunnel %s: probe over %v or %v Mbit/s", t.Interface, MaxProbeDuration, MaxProbeRateMbit)
		}
		g := t.Ping
		if g.WindowSeconds < g.IntervalSeconds*3 {
			return fmt.Errorf("tunnel %s: ping window holds fewer than 3 packets", t.Interface)
		}
		if g.LongWindowSeconds < g.WindowSeconds {
			return fmt.Errorf("tunnel %s: ping long window shorter than the window", t.Interface)
		}
		if g.RecoverLongLossPercent > g.MaxLongLossPercent || g.RecoverLongLossPercent < 0 {
			return fmt.Errorf("tunnel %s: recover_long_loss_percent above max_long_loss_percent", t.Interface)
		}
	}
	return nil
}

// Limits a responder accepts, whatever a neighbour asks.
const (
	MaxProbeDuration = 10 * time.Second
	MaxProbeRateMbit = 500
)

func setDefault(v *float64, d float64) {
	if *v == 0 {
		*v = d
	}
}

// Seconds turns a config value into a duration.
func Seconds(s float64) time.Duration {
	return time.Duration(s * float64(time.Second))
}
