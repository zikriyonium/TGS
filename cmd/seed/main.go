// Command seed creates simulated stations, devices and bindings in the
// database, so the simulator's data has somewhere to go. Station n gets the
// name Sim000n, the code TANZILSIM000n and the device ESP32-S3-SIM-00000n,
// which is what the simulator uses. Running it again changes nothing that
// exists.
//
// Environment: TGS_DATABASE_URL (or the -database-url flag).
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	devicespg "github.com/zikriyonium/TGS/internal/devices/pgstore"
	"github.com/zikriyonium/TGS/internal/fleet"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/simulation"
	"github.com/zikriyonium/TGS/internal/stations"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "seed: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	count := flag.Int("stations", 100, "number of simulated stations (1 to 5000)")
	dbURL := flag.String("database-url", os.Getenv("TGS_DATABASE_URL"), "PostgreSQL address (default: TGS_DATABASE_URL)")
	flag.Parse()

	if *count < 1 || *count > 5000 {
		return fmt.Errorf("-stations must be from 1 to 5000")
	}
	if *dbURL == "" {
		return fmt.Errorf("a database address is required: set -database-url or TGS_DATABASE_URL")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	pool, err := postgres.Connect(ctx, postgres.Options{URL: *dbURL})
	if err != nil {
		return err
	}
	defer pool.Close()

	stationRepo, err := stationspg.New(pool)
	if err != nil {
		return err
	}
	deviceRegistry, err := devicespg.New(pool)
	if err != nil {
		return err
	}
	quiet := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	svc, err := fleet.NewService(fleet.Deps{Stations: stationRepo, Devices: deviceRegistry, Logger: quiet})
	if err != nil {
		return err
	}

	created, existing := 0, 0
	for i := 1; i <= *count; i++ {
		device := simulation.DeviceIDFor(i)
		name := fmt.Sprintf("Sim%05d", i)

		st, err := svc.CreateStation(ctx, "seed", fleet.StationInput{Name: name, Village: name, District: "Loadtest", State: "Test"})
		switch {
		case err == nil:
			created++
		case apperr.CodeOf(err) == "station_code_taken":
			st, err = stationRepo.GetByCode(ctx, stations.StationCode("TANZIL"+strings.ToUpper(name)))
			if err != nil {
				return fmt.Errorf("station %s exists but cannot be read: %w", name, err)
			}
			existing++
		default:
			return fmt.Errorf("station %s: %w", name, err)
		}

		if _, err := svc.RegisterDevice(ctx, "seed", device, true); err != nil && apperr.CodeOf(err) != "device_exists" {
			return fmt.Errorf("device %s: %w", device, err)
		}

		if _, err := stationRepo.StationForDevice(ctx, device, time.Now()); err == nil {
			continue
		} else if apperr.KindOf(err) != apperr.KindNotFound {
			return fmt.Errorf("device %s: %w", device, err)
		}
		if _, err := svc.BindDevice(ctx, "seed", st.ID, device, time.Time{}); err != nil {
			return fmt.Errorf("binding %s to %s: %w", device, name, err)
		}

		if i%250 == 0 {
			fmt.Printf("%d of %d stations done\n", i, *count)
		}
	}

	fmt.Printf("seed: %d stations ready (%d created, %d existed already)\n", *count, created, existing)
	return nil
}
