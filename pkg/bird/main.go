// Package bird reads the state of BGP sessions and BFD from bird.
package bird

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/identw/bird-rtt-keeper/pkg/birdsocket"
)

var (
	stateRegex          = regexp.MustCompile(`State:\s+UP`)
	bgpEstablishedRegex = regexp.MustCompile(`(?m)^(?:[0-9]{4}[- ])?[ \t]*BGP state:[ \t]+Established[ \t\r]*$`)
	routesRegex         = regexp.MustCompile(`Routes:\s+(\d+)\s+imported,\s+(\d+)\s+exported`)
)

// Protocol is a BGP protocol.
type Protocol struct {
	Up               bool // not disabled, not down
	Established      bool
	PrefixesImported int
	PrefixesExported int
}

// Status is what one poll of bird returns.
type Status struct {
	Protocols map[string]Protocol
	Bfd       map[string]BfdSession // by neighbour address
}

// Read queries the given BGP protocols and the BFD sessions over one connection.
// A protocol bird does not know is missing from the result.
func Read(socket string, protocols []string) (*Status, error) {
	c, err := birdsocket.Dial(socket)
	if err != nil {
		return nil, fmt.Errorf("connect bird: %w", err)
	}
	defer func() { _ = c.Close() }()

	s := &Status{Protocols: map[string]Protocol{}, Bfd: map[string]BfdSession{}}
	for _, name := range protocols {
		out, err := c.Query("show protocols all " + name)
		if err != nil {
			continue
		}
		s.Protocols[name] = parseBgpProtocolOutput(out)
	}
	out, err := c.Query("show bfd sessions")
	if err == nil {
		for _, b := range parseBfdSessionsOutput(out) {
			s.Bfd[b.IP] = b
		}
	}
	return s, nil
}

func parseBgpProtocolOutput(show string) Protocol {
	p := Protocol{
		Up:          stateRegex.MatchString(show),
		Established: bgpEstablishedRegex.MatchString(show),
	}
	if m := routesRegex.FindStringSubmatch(show); m != nil {
		p.PrefixesImported, _ = strconv.Atoi(m[1])
		p.PrefixesExported, _ = strconv.Atoi(m[2])
	}
	return p
}

// Configure makes bird read its configuration again. A changed filter reloads the routes of
// its channel; the sessions stay up.
func Configure(socket string) error {
	c, err := birdsocket.Dial(socket)
	if err != nil {
		return fmt.Errorf("connect bird: %w", err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Query("configure"); err != nil {
		return fmt.Errorf("bird configure: %w", err)
	}
	return nil
}
