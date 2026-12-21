package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/imos64/Reservation-Continuity/internal/allocation"
	_ "github.com/lib/pq"
)

func main() {
	once := flag.Bool("once", false, "process at most one due booking, then exit")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv("DATABASE_URL"), *once); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, dsn string, once bool) error {
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("could not open DATABASE_URL")
	}
	defer db.Close()
	for ctx.Err() == nil {
		result, err := allocation.ProcessNext(ctx, db, allocation.Decide)
		if ctx.Err() != nil {
			return nil
		}
		if once {
			return err
		}
		if err != nil {
			log.Printf("allocation attempt failed: %v", err)
		} else if result != allocation.NoWork {
			continue // Other bookings may already be due.
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
	return nil
}
