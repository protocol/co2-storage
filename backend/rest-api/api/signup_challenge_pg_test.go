package api

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v4/pgxpool"
)

// TestSignupChallengePostgres runs the real SQL functions. It is skipped unless
// CO2_TEST_DATABASE_URL points at a scratch database.
func TestSignupChallengePostgres(t *testing.T) {
	url := os.Getenv("CO2_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("CO2_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	oldDB := db
	db = pool
	defer func() { db = oldDB }()

	dir := filepath.Join("..", "..", "postgres")
	auth, err := os.ReadFile(filepath.Join(dir, "03.auth.sql"))
	if err != nil {
		t.Fatal(err)
	}
	alt, err := os.ReadFile(filepath.Join(dir, "03.02.auth-alteration-2.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`CREATE EXTENSION IF NOT EXISTS "uuid-ossp"`, `CREATE EXTENSION IF NOT EXISTS pgcrypto`, `CREATE SCHEMA IF NOT EXISTS co2_storage_api`} {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	// 03.auth.sql drops its types first; create placeholders so the drops succeed.
	for _, m := range regexp.MustCompile(`DROP TYPE (co2_storage_api\.\w+) CASCADE`).FindAllStringSubmatch(string(auth), -1) {
		if _, err := pool.Exec(ctx, "CREATE TYPE "+m[1]+" AS (dummy int)"); err != nil {
			t.Fatal(err)
		}
	}
	for _, sql := range []string{string(auth), string(alt)} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}

	store := pgSignupStore{}
	acct := strings.ToLower(testAccount)
	mk := func(account, action string) string {
		n, _ := newNonce()
		if _, err := store.createChallenge(ctx, account, action, n, time.Minute); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// normal issue, then refresh gives a different token
	r1, err := store.consumeChallenge(ctx, acct, "issue", mk(acct, "issue"))
	if err != nil || !r1.SignedUp || !r1.Token.Valid || r1.Validity == nil {
		t.Fatalf("issue: %+v %v", r1, err)
	}
	r2, err := store.consumeChallenge(ctx, acct, "refresh", mk(acct, "refresh"))
	if err != nil || !r2.SignedUp || r2.Token.String == r1.Token.String {
		t.Fatalf("refresh: %+v %v (first %q)", r2, err, r1.Token.String)
	}

	// expired
	n := mk(acct, "issue")
	if _, err := pool.Exec(ctx, `update co2_storage_api.signup_challenges set expires_at = now() - interval '1 second' where nonce = $1`, n); err != nil {
		t.Fatal(err)
	}
	if r, err := store.consumeChallenge(ctx, acct, "issue", n); err != nil || r.SignedUp {
		t.Fatalf("expired: %+v %v", r, err)
	}

	// action mismatch must not consume the challenge; wrong account too
	n = mk(acct, "issue")
	if r, err := store.consumeChallenge(ctx, acct, "refresh", n); err != nil || r.SignedUp {
		t.Fatalf("mismatch: %+v %v", r, err)
	}
	if r, err := store.consumeChallenge(ctx, strings.ToLower(testAccount2), "issue", n); err != nil || r.SignedUp {
		t.Fatalf("wrong account: %+v %v", r, err)
	}
	if r, err := store.consumeChallenge(ctx, acct, "issue", n); err != nil || !r.SignedUp {
		t.Fatalf("genuine after failed attempts: %+v %v", r, err)
	}

	// replay
	if r, err := store.consumeChallenge(ctx, acct, "issue", n); err != nil || r.SignedUp {
		t.Fatalf("replay: %+v %v", r, err)
	}

	// 20 concurrent consumes of one challenge, also for a brand-new account
	for _, account := range []string{acct, strings.ToLower(testAccount2)} {
		n = mk(account, "issue")
		var wg sync.WaitGroup
		var mu sync.Mutex
		won := 0
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := store.consumeChallenge(ctx, account, "issue", n)
				if err != nil {
					t.Error(err)
					return
				}
				if r.SignedUp {
					mu.Lock()
					won++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if won != 1 {
			t.Fatalf("concurrent consume for %s: %d winners", account, won)
		}
	}
}
