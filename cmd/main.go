// bird-rtt-peers-checker (keeper): checks the tunnels under the BGP sessions of a bird host,
// exports what it finds as Prometheus metrics and, if asked, penalizes the failing ones.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/identw/bird-rtt-keeper/pkg/config"
	"github.com/identw/bird-rtt-keeper/pkg/keeper"
	"github.com/identw/bird-rtt-keeper/pkg/metrics"
)

// Set at build time: -ldflags "-X main.version=v1.0.0".
var version = "dev"

func main() {
	path := flag.String("config", "/etc/backbone-keeper/keeper.json", "Config file")
	check := flag.Bool("check", false, "Validate the config and exit")
	showVersion := flag.Bool("version", false, "Print the version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}
	cfg, err := config.Load(*path)
	if err != nil {
		log.Fatalf("config %s: %v", *path, err)
	}
	if *check {
		fmt.Printf("%s: %d tunnels\n", *path, len(cfg.Tunnels))
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("keeper %s: %d tunnels, probes on port %d, metrics on %s", version, len(cfg.Tunnels), cfg.Port, cfg.MetricsListen)
	keeper.New(cfg, metrics.New(version)).Run(ctx)
	log.Println("stopped")
}
