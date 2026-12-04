// Command participant-session issues a short-lived cookie for a synthetic
// participant on a local development database. It requires database access.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	_ "github.com/lib/pq"
)

func main() {
	participant := flag.String("participant", "", "existing synthetic participant ID")
	flag.Parse()
	if *participant == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := issue(*participant); err != nil {
		log.Fatal(err)
	}
}

func issue(participant string) error {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("could not open DATABASE_URL")
	}
	defer db.Close()

	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return fmt.Errorf("generate session: %w", err)
	}
	digest := sha256.Sum256(token[:])
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = db.ExecContext(ctx, `INSERT INTO public.participant_sessions (token_digest, participant_id, expires_at)
		VALUES ($1, $2, CURRENT_TIMESTAMP + INTERVAL '1 hour')`, digest[:], participant)
	if err != nil {
		return errors.New("could not issue session; check database setup, participant ID and write access")
	}
	_, err = fmt.Fprintln(os.Stdout, "rc_session="+base64.RawURLEncoding.EncodeToString(token[:]))
	return err
}
