# bird-rtt-keeper (bird-rtt-peers-checker)

A daemon for networks of BGP sessions over tunnels (WireGuard, GRE, IPIP, …) run by
[BIRD 2](https://bird.network.cz/). It checks every tunnel of the host for outages, loss, growing
latency and **rate limiting** (a provider throttling a link to 1 Mbit/s), exports what it finds as
Prometheus metrics and, if asked, **lowers the BGP preference** of the tunnels that fail, so that
traffic moves to healthy paths while the sessions stay up.

A Grafana dashboard: [`dashboards/keeper.json`](dashboards/keeper.json).
[Русская версия](README_ru.md).

## How it works

### The idea

Every host of the network runs the same daemon. For each tunnel of the host the daemon knows the
interface, its own and the peer's address inside the tunnel and the name of the BGP protocol in
bird (all from the config). It checks the tunnel, answers the checks the peer makes, exports the
results and, with the penalty on, tells bird to prefer other paths over a failing tunnel.

```
          host A                                         host B
┌───────────────────────────┐    tunnel (10.0.0.0/31)   ┌───────────────────────────┐
│ keeper                    │                           │                    keeper │
│  ping ────────────────────┼──── ICMP every second ───►│                           │
│  answers ─────────────────┼──── UDP stream R ────────►│ measures "in"             │
│  gets "out"  ◄────────────┼──── result ───────────────┼─                          │
│  measures "in"  ◄─────────┼──── UDP stream R ─────────┼─ answers                  │
│                           │                           │                           │
│  reads bird, /sys, wg     │                           │     reads bird, /sys, wg  │
│  penalty file ──► bird    │◄──────── BGP + BFD ──────►│    bird ◄── penalty file  │
└───────────────────────────┘                           └───────────────────────────┘
```

- Each host measures the direction it **receives** (`direction="in"`) and sends the result back:
  the sender sees it as `direction="out"`. Every direction is measured once, by the side that can
  see it, and a limit in one direction shows on that direction only.
- Nothing is guessed: tunnels are listed in the config, so a tunnel that is down or a session that
  is missing in bird still has its checks and metrics.

### Inside the daemon

At start the daemon reads and validates the config, then runs, for every tunnel:

| Loop | Every | Does |
|---|---|---|
| responder | always | listens on TCP and UDP 32486 on the tunnel address, sends streams the peer asks for |
| ping | 1 s, results per 30 s window | ICMP from the tunnel address to the peer's; loss, min/avg/max RTT, the daily baseline |
| counters | 10 s | interface statistics: receive rate, its peak, error growth; the WireGuard handshake age |
| probe | 5–10 min, 1 min after a failure | asks the peer for a stream and measures it, unless traffic already proved the rate |

and once per host:

| Loop | Every | Does |
|---|---|---|
| bird | 30 s | `show protocols all <proto>`, `show bfd sessions` over the control socket — metrics only |
| penalty | 5 s, if enabled | compares the set of failing tunnels with the file, rewrites it and runs `configure` |
| metrics | — | HTTP `/metrics` on `metrics_listen` |

Sockets bind with `IP_FREEBIND`: the daemon starts before the tunnels exist and picks them up when
they appear.

### A probe, step by step

1. Host B decides to probe the tunnel to A. If B received at least R over any 10 seconds since the
   last decision, the traffic proved the rate: B records `proven` and waits for the next turn.
2. B connects to A over TCP on A's tunnel address and sends `start`: id, rate, duration, packet
   size. B ignores its own stream in the receive peak for the duration.
3. A checks the limits (rate, duration, its free stream slots, the request comes from the peer of
   this tunnel) and answers `ok` or `busy`.
4. A sends UDP packets at an even pace for the duration. Each carries a 24-byte header: magic
   `BKP1`, the probe id, a sequence number and the send time. If the queue on A is full, A stops at
   the duration plus 500 ms anyway and counts the rest as sent: the loss shows on B instead of a
   stalled probe.
5. A sends `done` with the number of packets sent. B waits a second for late packets and computes:
   - rate — bytes received over the time the stream took;
   - loss — 1 − received / sent;
   - delay growth — median one-way delay of the last 10 % of packets minus that of the first 10 %
     (clocks need not be in sync: only the difference counts).
6. B sends the result back to A over the same TCP connection. B records it as `in`, A as `out`.

The results are judged against the thresholds of the tunnel: loss, rate below a share of R, delay
growth. A policer shows as loss, a shaper as delay growth.

### From results to a decision

- `ping`, `probe` and `probe_out` vote: a check fails when 2 of its last 3 results failed and
  passes again when fewer than 2 of the last 3 did. One bad window does not flip it.
- `errors` and `handshake` are decided by the last result.
- `loss` is decided by the last result too, but each result already covers the long window (10
  minutes of ping), and it has two thresholds: it fails above 1 % and passes again only below 0.5 %.
- `tunnel_ok` is 1 when all checks of the tunnel pass. State changes are logged.
- A probe the peer does not answer (no keeper, an older one, the tunnel is down) is `error`: it
  is counted, but it neither fails nor passes the check — `ping` covers an outage.

### The penalty loop

When enabled, every 5 seconds the daemon collects the tunnels this host **sends** badly over:
`ping`, `loss`, `errors`, `handshake` or `probe_out` fails, and the check has passed at least once
since the start. A tunnel stays in the list for a hold after it recovers; the hold grows when the
tunnel flaps. When `peer_share` of the tunnels to a neighbour are in the list, all its tunnels are.
If the list changed, the
daemon writes the peer addresses to the penalty file (a temporary file renamed over it) and runs
`configure` over the bird socket. bird re-evaluates the import filters of the changed channels;
the filter lowers `bgp_local_pref` of routes from listed peers, best paths and ECMP are recomputed,
and the BGP and BFD sessions stay up. See [Penalty](#penalty) for the filter.

### Timing

| Problem | Noticed after |
|---|---|
| outage, heavy loss | 1–1.5 min (2 ping windows) |
| dead WireGuard | 3 min without a handshake |
| rate limiting | the next probe (≤ 10 min) and its retry (1 min); `probe_out` once the peer sends its result |
| steady loss of a few percent | the `loss` check: once 10 minutes of ping show more than 1 % |
| recovery | 2 good results of 3 (`loss`: below 0.5 % over 10 minutes); the penalty is lifted after the hold, 10 minutes or longer if the tunnel flaps |

### Traffic and load

A probe at 20 Mbit/s for 3 s is about 7.5 MB, once every 5–10 minutes per tunnel and direction,
and none when the tunnel carries that rate anyway. Ping is one small packet per second. The
daemon itself takes little CPU and about 20 MB of memory.

### When something is missing

| Situation | Behaviour |
|---|---|
| the peer runs no keeper | probes are `error`, ping and the rest work |
| bird is down or the socket is missing | `bird_up` = 0, BGP/BFD metrics stale, checks go on; the penalty retries |
| the tunnel interface is missing | `errors` (and `handshake`) fail; no penalty until they have passed once |
| the daemon restarts | votes start over, nothing penalized, the file is rewritten if it differs |
| the daemon stops | the penalty file keeps its last state until the daemon runs again |

## Checks

| Check | Catches | How | Fails when |
|---|---|---|---|
| `ping` | outage, loss, latency without load | ICMP every second, 30 s window | loss > 5 % or average RTT more than 50 ms over the baseline (lowest over a day) |
| `loss` | steady loss that slows TCP down | the packets of the ping windows over 10 minutes | loss > 1 %; passes again below 0.5 % |
| `probe` | rate limiting: policers and shapers | the peer sends a UDP stream of R Mbit/s for 3 s, we measure what arrived | loss > 5 %, rate < 80 % of R or the delay grew by more than 50 ms over the stream |
| `probe_out` | the same for the outbound direction | the peer measures our stream and sends the result back | as `probe` |
| `errors` | errors of the tunnel interface | growth of `rx_errors + tx_errors + tx_carrier_errors + collisions` over 5 minutes | more than 10 |
| `handshake` | dead WireGuard | `wg show <iface> latest-handshakes` | older than 3 minutes or none |

`ping`, `probe` and `probe_out` fail on 2 of their last 3 results, `errors`, `handshake` and `loss`
at once.

### Loss over a long window

One TCP stream slows down in proportion to `1/√loss` and to RTT: at 50 ms, 1 % of loss caps it
near 2.6 Mbit/s and 3 % near 1.5 Mbit/s, whatever the tunnel holds. `ping` (5 % of 30 packets)
and the probe (a UDP stream at a fixed rate) do not see that: they pass at 3 % of loss. The 30
packets of one window cannot tell 1 % from 3 %, so `loss` adds up the windows of the last
`long_window_seconds` (600 packets) and judges once they cover half of it. The two thresholds keep
a loss near 1 % from flapping the check. A tunnel that loses from the start never passes `loss`,
so `loss` waits for `ping` to pass once instead of passing itself.
`tunnel_ok` is all checks of the tunnel passing.

### Probe

- A policer drops what exceeds its rate: loss under load. A shaper queues: the delay grows towards
  the end of the stream. Policers usually let a bucket of hundreds of KB through, hence 3 seconds.
- The sender sets the rate, so it does not depend on RTT: the same thresholds work near and far.
- Skip: when the tunnel itself received ≥ R since the last probe (the highest 10-second rate),
  it proved the rate and no probe runs (`probe_runs_total{result="proven"}`). Our own probe does
  not count.
- Schedule: every `interval`–`2×interval` (5–10 minutes), after a failure in `retry` (1 minute).
- A peer without the keeper gives `result="error"`, which does not fail the check.
- The answering side sends at most 4 streams at once and one per tunnel, at most 500 Mbit/s and
  10 s per stream, and only to the peer's address of that tunnel.

Control goes over TCP, the stream over UDP, both on the tunnel addresses and one port (32486).
Messages are described in `pkg/probe/wire.go`.

## Penalty

Off by default; `penalty.enabled` turns it on. A tunnel this host **sends** badly over (`ping`,
`errors`, `handshake` or `probe_out` fails) gets a low `bgp_local_pref`: any healthy path wins over
any penalized one, and the BGP session stays up. Without another path the traffic still uses the
penalized one. The inbound direction (`probe`) is not penalized here: `local_pref` steers only
outbound traffic, so the peer penalizes it on its side.

- The keeper writes the peer addresses of such tunnels to `penalty.file` and runs
  `birdc configure`; bird reloads the routes of the channels, the sessions stay up:
  ```
  define backbone_penalized = [ 10.0.0.1 ];
  ```
  With nothing penalized the set holds `0.0.0.0`: bird does not accept an empty set.
- A tunnel stays penalized for a hold after its checks pass again, so that it does not flap. The
  hold is `penalty.hold_seconds` (600) times 2^(n−1), at most `penalty.max_hold_seconds` (3600),
  where n is the number of times the tunnel was penalized, halved every
  `penalty.flap_decay_seconds` (3600). A tunnel that fails again right after each lift settles
  near a 36-minute hold; one that stays good gets the 10 minutes back.
- When `penalty.peer_share` (0.5) of the tunnels to one neighbour are penalized for their own
  checks, all its tunnels are, with the same kind of hold. Several transports to one host failing
  in turn mean the host or its uplink is the problem; penalizing them one by one only moves the
  traffic between them, and every change of the best paths moves some connections of other
  paths too (ECMP hashes over the whole set). Above 1 turns it off. A neighbour with one tunnel
  does not count.
- After a restart the keeper starts with no tunnel penalized. A check that has not passed once
  since the start does not penalize: the interface may come up after the keeper. A tunnel bad from
  the start shows in the metrics but is not penalized.

### bird configuration

Include the file before the protocols and check the set in the import filter of every session.
Shift the preference of healthy paths above the range of your own priorities (here 1..1000), so
that any healthy path wins over any penalized one and the order of priorities stays within both:

```
include "/etc/bird/backbone-penalty.conf";

protocol bgp peer_b_wg {
  local 10.0.0.0 as 65001;
  neighbor 10.0.0.1 as 65002;
  direct;
  bfd on;
  ipv4 {
    import filter {
      bgp_local_pref = 1100;                                   # priority 100 + 1000
      if from ~ backbone_penalized then bgp_local_pref = 100;  # priority 100
      accept;
    };
    export all;
  };
}
```

Create the file once with `define backbone_penalized = [ 0.0.0.0 ];` (readable by bird) before
bird starts. The set holds addresses, not prefixes: `from ~ [ 10.0.0.1/32 ]` passes `bird -p` but
fails on every route at run time and rejects it.

## Config

`/etc/backbone-keeper/keeper.json` (`-config`). Validate: `bird-rtt-peers-checker -check -config <file>`.

```json
{
  "port": 32486,
  "metrics_listen": "127.0.0.1:9574",
  "bird_socket": "/run/bird/bird.ctl",
  "penalty": {"enabled": false},
  "tunnels": [
    {
      "interface": "wg-host-b",
      "peer": "host-b",
      "transport": "wg",
      "protocol": "peer_b_wg",
      "local_address": "10.0.0.0",
      "peer_address": "10.0.0.1",
      "wireguard": true,
      "mtu": 1420,
      "probe": {"rate_mbit": 20},
      "ping": {},
      "errors": {}
    }
  ]
}
```

`protocol` is the name of the BGP protocol in bird (metrics and the session state); `peer` and
`transport` are labels. Zero means "not set" everywhere: the default applies.

| Field | Default | |
|---|---|---|
| `probe.rate_mbit` | 20 | R: the rate the tunnel must hold |
| `probe.duration_seconds` | 3 | stream length (at most 10) |
| `probe.interval_seconds` | 300 | a probe every interval…2×interval |
| `probe.retry_seconds` | 60 | after a failure |
| `probe.max_loss_percent` | 5 | |
| `probe.min_rate_ratio` | 0.8 | share of R the stream must show |
| `probe.max_delay_growth_ms` | 50 | |
| `probe.packet_size` | `mtu − 28` or 1200 | UDP payload of a packet |
| `ping.interval_seconds` | 1 | |
| `ping.window_seconds` | 30 | window of one result |
| `ping.max_loss_percent` | 5 | |
| `ping.max_rtt_growth_ms` | 50 | average RTT over the lowest of a day |
| `ping.long_window_seconds` | 600 | the `loss` check |
| `ping.max_long_loss_percent` | 1 | `loss` fails above |
| `ping.recover_long_loss_percent` | half of the max | `loss` passes again below |
| `errors.window_seconds` | 300 | |
| `errors.max` | 10 | |
| `penalty.enabled` | false | [penalty](#penalty) |
| `penalty.file` | `/etc/bird/backbone-penalty.conf` | |
| `penalty.hold_seconds` | 600 | the hold after the first penalty |
| `penalty.max_hold_seconds` | 3600, or `hold_seconds` if longer | the hold doubles with flaps up to this |
| `penalty.flap_decay_seconds` | 3600 | half-life of the flap count |
| `penalty.peer_share` | 0.5 | share of a neighbour's tunnels that penalizes all of them; above 1: off |

Addresses are the IPv4 addresses of the tunnel. Sockets bind with `IP_FREEBIND`, so the daemon
starts before the tunnel is up.

## Metrics

Prefix `bird_rtt_keeper_`; tunnel metrics carry `interface`, `peer`, `transport`.

| Metric | Labels | |
|---|---|---|
| `tunnel_ok` | | all checks of the tunnel pass |
| `check_ok` | `check` | `ping`, `loss`, `probe`, `probe_out`, `errors`, `handshake` |
| `penalized` | | the tunnel is penalized |
| `peer_penalized` | | penalized with the other tunnels to its peer |
| `penalty_hold_seconds` | | the hold of the tunnel's own penalty now |
| `penalty_updates_total` | `result` | rewrites of the penalty file with `birdc configure`: `ok`, `error` |
| `tunnel_info` | `protocol`, `local_address`, `peer_address` | always 1 |
| `probe_target_bits_per_second` | | R |
| `probe_rate_bits_per_second` | `direction` | what the last stream delivered |
| `probe_loss_ratio` | `direction` | 0..1 |
| `probe_delay_growth_seconds` | `direction` | delay growth over the stream |
| `probe_timestamp_seconds` | `direction` | time of the last result |
| `probe_runs_total` | `result` | `ok`, `fail`, `error`, `proven` |
| `ping_loss_ratio` | | the last window |
| `ping_long_loss_ratio` | | the long window (`loss`) |
| `ping_rtt_seconds` | `stat` | `min`, `avg`, `max`, `baseline` |
| `rx_bits_per_second` | | receive rate over 10 s |
| `rx_peak_bits_per_second` | | highest since the last probe decision |
| `interface_error_growth` | | errors within the window |
| `interface_counter` | `counter` | interface statistics (`rx_bytes`, `tx_dropped`, …) |
| `wireguard_handshake_age_seconds` | | −1 without a handshake |
| `bgp_up`, `bgp_established` | `protocol` | from bird, every 30 s |
| `bgp_prefixes` | `protocol`, `direction` | `imported`, `exported` |
| `bfd_up` | | BFD session to the peer address |
| `bird_up` | — | bird answered |
| `build_info` | `version` | |

## Build and run

```bash
go build -ldflags "-X main.version=v1.0.0" -o bird-rtt-peers-checker ./cmd/
./bird-rtt-peers-checker -config /etc/backbone-keeper/keeper.json
```

Needs root or `CAP_NET_RAW` (ICMP), the `wg` tool for WireGuard tunnels, access to the bird socket
and, with the penalty on, write access to the directory of the penalty file. Firewall: TCP and UDP
32486 between the tunnel addresses.

Release: a `v*` tag builds `bird-rtt-peers-checker` (amd64) and `bird-rtt-peers-checker-arm64`;
SHA-256 sums are in the release notes (and in `sha256sums.txt`).

## Tested

Two hosts in network namespaces, WireGuard and plain tunnels, the limit only from A to B:

| | policer 1 Mbit/s (iptables hashlimit) | shaper 1 Mbit/s (`fq maxrate`) |
|---|---|---|
| probe rate | 1.27 of 20 Mbit/s | 0.97 of 20 Mbit/s |
| loss | 93.6 % | 93.1 % |
| delay growth | ~0 | 654 ms |

B to A kept 20 Mbit/s without loss, and A showed B's measurement as `direction="out"`. With three
hosts on BIRD 2.14 the probes never brought BFD (300 ms × 5) or BGP down under policers and shapers
down to 300 kbit/s; with the penalty on, a throttled tunnel left ECMP within a probe retry and came
back after the hold, without a session reset.
