package bird

import (
	"bufio"
	"regexp"
	"strings"
)

// Address, interface, state, since (one or two words), interval, timeout.
var bfdSessionLineRegex = regexp.MustCompile(`^(?:\d{4}[- ])?\s*([0-9a-fA-F:.]+)\s+\S+\s+(\S+)\s+.*?\s([\d.]+)\s+([\d.]+)\s*$`)

// BfdSession describes a BFD session reported by bird.
type BfdSession struct {
	IP    string
	State bool // true when State is "Up"
}

func parseBfdSessionsOutput(show string) []BfdSession {
	var sessions []BfdSession
	scanner := bufio.NewScanner(strings.NewReader(show))
	for scanner.Scan() {
		m := bfdSessionLineRegex.FindStringSubmatch(scanner.Text())
		if m == nil || !strings.ContainsAny(m[1], ".:") {
			continue
		}
		sessions = append(sessions, BfdSession{IP: m[1], State: strings.EqualFold(m[2], "Up")})
	}
	return sessions
}
