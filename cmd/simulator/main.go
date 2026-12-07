// Command simulator runs a simulated fleet of towers and prints a summary of
// what the backend would receive. With -mqtt it also publishes every message
// to an MQTT broker.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/mqttx"
	"github.com/zikriyonium/TGS/internal/simulation"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "simulator: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	name := flag.String("scenario", "baseline", "scenario to run: baseline or chaos")
	stations := flag.Int("stations", 10, "number of virtual stations")
	duration := flag.Duration("duration", time.Hour, "simulated time span")
	interval := flag.Duration("interval", time.Minute, "time between samples")
	seed := flag.Uint64("seed", 1, "seed; the same seed gives the same data")
	broker := flag.String("mqtt", "", "MQTT broker URL (for example tcp://127.0.0.1:1883); empty means do not publish")
	flag.Parse()

	start := time.Date(2026, 12, 3, 0, 30, 0, 0, time.UTC)

	var sc simulation.Scenario
	switch *name {
	case "baseline":
		sc = simulation.Baseline(start, *stations, *duration, *interval, *seed)
	case "chaos":
		sc = simulation.Chaos(start, *stations, *duration, *interval, *seed)
	default:
		return fmt.Errorf("unknown scenario %q: use baseline or chaos", *name)
	}

	res, err := simulation.Run(sc)
	if err != nil {
		return err
	}
	s := simulation.Summarize(res)

	fmt.Printf("scenario:      %s (seed %d)\n", sc.Name, *seed)
	fmt.Printf("stations:      %d\n", len(sc.Stations))
	fmt.Printf("messages:      %d (%d distinct records)\n", s.Deliveries, s.Unique)
	fmt.Printf("duplicates:    %d\n", s.Duplicates)
	fmt.Printf("from backlog:  %d\n", s.Buffered)
	fmt.Printf("out of order:  %d\n", s.OutOfOrder)
	fmt.Printf("unsynced:      %d\n", s.Unsynced)
	fmt.Printf("with faults:   %d\n", s.Faulted)
	fmt.Printf("undelivered:   %d\n", s.Undelivered)

	if *broker == "" {
		return nil
	}

	ctx := context.Background()
	client, err := mqttx.Connect(ctx, mqttx.Options{
		BrokerURL:    *broker,
		ClientID:     fmt.Sprintf("tgs-simulator-%d", time.Now().UnixNano()),
		CleanSession: true,
	})
	if err != nil {
		return err
	}
	defer client.Close()

	published, err := simulation.PublishAll(ctx, client, res)
	fmt.Printf("published:     %d\n", published)
	return err
}
