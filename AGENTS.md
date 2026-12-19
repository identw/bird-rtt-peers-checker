# AGENTS.md — bird-rtt-keeper

Read [README.md](README.md) first: it describes what the daemon does. This file holds what the
README does not: why it is built this way, what must not break, and what is left to do.

## Layout

| Path | |
|---|---|
| `cmd/main.go` | flags (`-config`, `-check`, `-version`), signals, start |
| `pkg/config` | JSON config: defaults (0 = not set), validation |
| `pkg/keeper` | per-tunnel loops, votes, bird polling; `penalty.go` — the penalty |
| `pkg/probe` | probe wire format, responder (`Endpoint`), prober, analysis |
| `pkg/ping` | ICMP windows (pro-bing, privileged), the daily RTT baseline |
| `pkg/counters` | `/sys/class/net/<if>/statistics`, receive rate and peak, error growth |
| `pkg/wg` | `wg show <if> latest-handshakes` |
| `pkg/bird`, `pkg/birdsocket` | bird control socket: read line by line, `show protocols`, `show bfd sessions`, `configure` |
| `pkg/metrics` | Prometheus metrics, prefix `bird_rtt_keeper_` |
| `dashboards/keeper.json` | Grafana dashboard; regenerate it when metrics change |

## Decisions and why

- **Never `disable` a BGP protocol.** v0 did; a disabled session hides the tunnel from checks and
  takes the last path away. The keeper observes and, at most, lowers `local_pref`.
- **A fixed-rate UDP probe, not a TCP transfer.** The sender sets the rate, so the result does not
  depend on RTT; loss shows a policer, delay growth shows a shaper.
- **Each host measures what it receives.** Every direction is measured once; the result goes back
  to the sender (`probe_out`). One symmetric daemon, no client/server roles.
- **Fail-open.** A peer without the keeper (`error`) does not fail the probe; a check that has not
  passed once since the start does not penalize; after a restart nothing is penalized. When unsure,
  leave the tunnel as it is.
- **Penalty: healthy paths get `priority + 1000`, penalized ones `priority`** (in the bird filter,
  not in the keeper). Any healthy path beats any penalized one; the order of priorities holds in
  both groups. Subtracting from bad paths cannot do that (`local_pref` is unsigned, priorities
  differ). The keeper only lists peers; it never raises a path.
- **Only the sending side penalizes.** `local_pref` steers outbound traffic, so a host penalizes on
  `ping`, `errors`, `handshake`, `probe_out`, never on its inbound `probe`.
- **Skip the probe when traffic proved the rate** (`proven`): busy tunnels are not loaded more.
- **`loss`: ping packets summed over 10 minutes, two thresholds.** One TCP stream is capped by
  `1/√loss`; 1–3 % ruins it while `ping` (5 % of 30 packets) and the probe pass. 30 packets cannot
  tell 1 % from 3 %, 600 can. It waits for `ping` to pass once, not for itself: a tunnel lossy
  from the start would never pass it.
- **Penalize the neighbour, not the transport, when most of its tunnels fail** (`peer_share`).
  Transports to a sick host fail in turn; penalizing them one by one changed the best paths every
  few minutes, and with exits that NAT every change moves some connections to another exit, where
  they are reset (a 1.3 GB image pull, Dec 2026). A replay of that log: 34 reloads in 2.5 h
  before, 17 with the peer rule and the growing hold.
- **A hold that doubles with flaps** (`max_hold_seconds`, `flap_decay_seconds`), like BGP route
  flap dampening: a tunnel bad right after each lift settles near a 36-minute hold.

## Invariants

- The probe wire format (`pkg/probe/wire.go`) is shared by hosts running different versions:
  change it only compatibly (new optional fields).
- Responder limits: 4 streams per host, 1 per tunnel, ≤ 500 Mbit/s, ≤ 10 s, only to the tunnel's
  peer address. The sender stops at the duration + 500 ms and reports the planned packets as
  sent, so a queue on the sender counts as loss instead of blocking.
- The penalty file is a set of **addresses**: `define backbone_penalized = [ 10.0.0.1 ];`, with
  `0.0.0.0` for none (bird has no empty sets). Written atomically, owner and mode kept.
- 0 in the config means "not set". Do not give a field a meaningful zero.
- Metric names and labels are used by the dashboard and alerts: rename them only together.

## Pitfalls already hit

- `from ~ [ 10.0.0.1/32 ]` (an address against a prefix set) passes `bird -p` but fails on every
  route at run time ("~ applied on unknown type pair") and the filter rejects it. Test filters on
  a running bird, not only with `bird -p`.
- bird answers in chunks: a reply ends at a line with a 4-digit code and a space, not at the end
  of a read.
- A shaper on the sender blocks UDP writes: without a write deadline the probe timed out.
- `pkill -f keeper` in a test script kills the shell running it; use `pkill -x` or `pgrep`.
- Sandboxes and containers often lack `tbf`, `netem`, `police`, ipip/gre and multipath routes:
  use an iptables `hashlimit` policer and `fq maxrate` as a shaper; check ECMP in bird
  (`show route export <kernel protocol>`), not in the kernel table.

## Tests

```bash
go vet ./... && go test ./...
golangci-lint run
```

Go 1.27. Unit tests cover the config, the bird socket and parsers, the probe over loopback
(policed and shaped synthetic streams), counters, votes and the penalty file. Anything touching
bird filters, BFD or real tunnels needs a stand: two or three hosts (network namespaces or
containers) with WireGuard and bird.

## Not done yet

- Keep the flap counts across restarts (the hold grows, but a restart forgets it).
- "Bad on every tunnel of the host" (this host, all neighbours) means the host is the problem:
  alert, do not penalize. The peer rule is the other case: one neighbour, all its transports.
- A second penalty level (out of ECMP but above backups).
- Passive signals: comparing counters with the peer, RTT under load, TCP stats of the BGP session.
- A shaper with a deep buffer (`tbf`, a provider's): a probe might delay BFD past its timeout;
  not reproduced on a stand yet.
