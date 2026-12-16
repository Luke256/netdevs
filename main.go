package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/labstack/echo/v5"
)

func envString(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
		slog.Warn("invalid duration in environment variable, using default", "key", key, "value", v, "default", fallback)
	}
	return fallback
}

func main() {
	addr := flag.String("addr", envString("NETDEVS_ADDR", ":8080"), "HTTP listen address (env: NETDEVS_ADDR)")
	dbPath := flag.String("db", envString("NETDEVS_DB", defaultDBPath), "SQLite database file path (env: NETDEVS_DB)")
	subnetStr := flag.String("subnet", envString("NETDEVS_SUBNET", "192.168.10.0/24"), "IPv4 CIDR subnet to scan (env: NETDEVS_SUBNET)")
	cacheTTL := flag.Duration("cache-ttl", envDuration("NETDEVS_CACHE_TTL", 30*time.Second), "Scan result cache TTL (env: NETDEVS_CACHE_TTL)")
	udpInterval := flag.Duration("udp-interval", envDuration("NETDEVS_UDP_INTERVAL", 5*time.Millisecond), "Interval between UDP probe packets (env: NETDEVS_UDP_INTERVAL)")
	pollInterval := flag.Duration("poll-interval", envDuration("NETDEVS_POLL_INTERVAL", 200*time.Millisecond), "Interval between ARP table polls (env: NETDEVS_POLL_INTERVAL)")
	updateOUIOnly := flag.Bool("update-oui", false, "Update the IEEE OUI database and exit")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, err := OpenStore(*dbPath)
	if err != nil {
		slog.Error("failed to open database", "path", *dbPath, "error", err)
		os.Exit(1)
	}
	defer store.Close()

	if *updateOUIOnly {
		res, err := store.UpdateOUI(ctx)
		if err != nil {
			slog.Error("failed to update OUI database", "error", err)
			os.Exit(1)
		}
		if res.NotModified {
			fmt.Printf("OUI data is up to date (%d entries).\n", res.Count)
		} else {
			fmt.Printf("OUI data updated successfully (%d entries).\n", res.Count)
		}
		return
	}

	subnet, err := netip.ParsePrefix(*subnetStr)
	if err != nil {
		slog.Error("invalid subnet CIDR", "subnet", *subnetStr, "error", err)
		os.Exit(1)
	}

	cfg := DefaultScanConfig()
	cfg.Subnet = subnet
	cfg.CacheTTL = *cacheTTL
	cfg.UDPInterval = *udpInterval
	cfg.PollInterval = *pollInterval

	scanner, err := NewScanManager(ctx, NewProbeBackend(), cfg)
	if err != nil {
		slog.Error("failed to initialize scanner", "error", err)
		os.Exit(1)
	}

	e := NewEchoServer(store, scanner)

	startCfg := echo.StartConfig{
		Address:    *addr,
		HideBanner: true,
		BeforeServeFunc: func(s *http.Server) error {
			// Disable WriteTimeout so long-lived SSE scan streams are never cut off.
			s.WriteTimeout = 0
			return nil
		},
	}

	slog.Info("starting netdevs web server", "addr", *addr, "subnet", subnet.String(), "db", *dbPath, "cache_ttl", cfg.CacheTTL)
	if err := startCfg.Start(ctx, e); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server exited with error", "error", err)
		os.Exit(1)
	}
}
