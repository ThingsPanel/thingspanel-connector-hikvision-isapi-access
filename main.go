package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type snapshot struct {
	CollectedAt time.Time `json:"collected_at"`
	Doors       []Door    `json:"doors"`
	Events      []Event   `json:"events"`
	Status      string    `json:"connection_status"`
}

func main() {
	if os.Getenv("CONNECTOR_SERVICE_IDENTIFIER") != "" {
		if err := runPlugin(); err != nil {
			log.Fatal(err)
		}
		return
	}
	base := flag.String("url", os.Getenv("HIKVISION_URL"), "Device base URL, or HIKVISION_URL")
	doors := flag.String("doors", os.Getenv("HIKVISION_DOOR_IDS"), "Comma-separated configured door IDs")
	lookback := flag.Duration("lookback", 5*time.Minute, "Historical event lookback")
	every := flag.Duration("interval", 30*time.Second, "Polling interval")
	timeout := flag.Duration("timeout", 8*time.Second, "Request timeout")
	flag.Parse()
	if *base == "" || *doors == "" {
		log.Fatal("set -url and -doors (or HIKVISION_URL and HIKVISION_DOOR_IDS)")
	}
	c, err := NewClient(*base, os.Getenv("HIKVISION_USERNAME"), os.Getenv("HIKVISION_PASSWORD"), *timeout)
	if err != nil {
		log.Fatal(err)
	}
	ids := strings.Split(*doors, ",")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	enc := json.NewEncoder(os.Stdout)
	for {
		now := time.Now()
		s := snapshot{CollectedAt: now, Status: "reachable"}
		ok := true
		for _, raw := range ids {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			d, e := c.ReadDoor(ctx, id)
			if e != nil {
				log.Printf("door %s read failed: %v", id, e)
				ok = false
				continue
			}
			s.Doors = append(s.Doors, d)
		}
		ev, e := c.SearchEvents(ctx, now.Add(-*lookback), now, 100, 100)
		if e != nil {
			log.Printf("event query failed: %v", e)
			ok = false
		} else {
			s.Events = ev
		}
		if !ok {
			s.Status = "partial_or_unreachable"
		}
		if err := enc.Encode(s); err != nil {
			log.Fatal(err)
		}
		timer := time.NewTimer(*every)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
