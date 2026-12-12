// Package wg reads the latest handshake of a WireGuard interface.
package wg

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// LatestHandshake returns the latest handshake of the only peer of iface;
// zero time when there was none.
func LatestHandshake(ctx context.Context, iface string) (time.Time, error) {
	out, err := exec.CommandContext(ctx, "wg", "show", iface, "latest-handshakes").Output()
	if err != nil {
		return time.Time{}, fmt.Errorf("wg show %s: %w", iface, err)
	}
	return parse(string(out))
}

// parse reads "<public key>\t<unix time>" lines and returns the latest one.
func parse(out string) (time.Time, error) {
	var latest int64
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("handshake %q: %w", line, err)
		}
		latest = max(latest, v)
	}
	if latest == 0 {
		return time.Time{}, nil
	}
	return time.Unix(latest, 0), nil
}
