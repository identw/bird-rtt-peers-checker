// Package probe checks that a tunnel holds a rate: the neighbour sends a UDP stream at that
// rate through the tunnel, the receiver measures what arrived.
//
// Control goes over TCP between the tunnel addresses, one connection per probe, JSON lines:
//
//	receiver → sender  {"type":"start","id":…,"rate_bps":…,"duration_ms":…,"size":…}
//	sender → receiver  {"type":"ok"} or {"type":"busy","reason":…}
//	sender → receiver  UDP packets to the receiver's tunnel address, same port
//	sender → receiver  {"type":"done","sent":…}
//	receiver → sender  {"type":"result","result":{…}}
//
// The receiver checks its inbound direction; the sender learns the result of its outbound one.
package probe

import (
	"encoding/binary"
	"errors"
	"time"

	"github.com/identw/bird-rtt-keeper/pkg/config"
)

var magic = [4]byte{'B', 'K', 'P', '1'}

// Packet header: magic, probe id, sequence number, send time in nanoseconds on the
// sender's monotonic clock (only differences matter).
type header struct {
	ID     uint64
	Seq    uint32
	SendNs int64
}

func (h header) put(b []byte) {
	copy(b[0:4], magic[:])
	binary.BigEndian.PutUint64(b[4:12], h.ID)
	binary.BigEndian.PutUint32(b[12:16], h.Seq)
	binary.BigEndian.PutUint64(b[16:24], uint64(h.SendNs))
}

var errNotProbe = errors.New("not a probe packet")

func parseHeader(b []byte) (header, error) {
	if len(b) < config.HeaderSize || [4]byte(b[0:4]) != magic {
		return header{}, errNotProbe
	}
	return header{
		ID:     binary.BigEndian.Uint64(b[4:12]),
		Seq:    binary.BigEndian.Uint32(b[12:16]),
		SendNs: int64(binary.BigEndian.Uint64(b[16:24])),
	}, nil
}

// Request is what the receiver asks for.
type Request struct {
	RateBps  float64
	Duration time.Duration
	Size     int
}

// Packets is how many packets the stream has.
func (r Request) Packets() int {
	n := int(r.RateBps * r.Duration.Seconds() / float64(r.Size*8))
	return max(n, 1)
}

// Result is what arrived. Rate counts UDP payload, as the request does.
type Result struct {
	RateBps     float64       `json:"rate_bps"`
	Loss        float64       `json:"loss"` // 0..1
	DelayGrowth time.Duration `json:"delay_growth_ns"`
	Sent        int           `json:"sent"`
	Received    int           `json:"received"`
}

type message struct {
	Type       string  `json:"type"`
	ID         uint64  `json:"id,omitempty"`
	RateBps    float64 `json:"rate_bps,omitempty"`
	DurationMs int64   `json:"duration_ms,omitempty"`
	Size       int     `json:"size,omitempty"`
	Sent       int     `json:"sent,omitempty"`
	Reason     string  `json:"reason,omitempty"`
	Result     *Result `json:"result,omitempty"`
}
