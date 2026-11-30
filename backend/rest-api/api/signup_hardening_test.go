package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

const testNonce = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestZeroAddressRejectedBeforeVerifierAndStore(t *testing.T) {
	const zero = "0x0000000000000000000000000000000000000000"
	e := newEnv(t)
	verifierCalls := 0
	e.h.verify = func(common.Address, string, uint8, [32]byte, [32]byte) (bool, error) {
		verifierCalls++
		return true, nil
	}
	if rec := post(e.h.challenge, fmt.Sprintf(`{"account":%q,"action":"issue"}`, zero)); rec.Code != 400 {
		t.Errorf("challenge: got %d", rec.Code)
	}
	for _, action := range []string{"issue", "refresh"} {
		rec := post(e.h.signup, signupBody(zero, signupMessage(zero, action, testNonce), nil))
		if rec.Code != 400 {
			t.Errorf("signup %s: got %d", action, rec.Code)
		}
	}
	if verifierCalls != 0 || len(e.store.rows) != 0 || e.store.tokens != 0 || len(e.store.calls) != 0 {
		t.Errorf("zero address reached verifier/store: verifier=%d rows=%d tokens=%d", verifierCalls, len(e.store.rows), e.store.tokens)
	}
	if validAccount(zero) || !validAccount(testAccount) {
		t.Error("validAccount: zero must be rejected, a normal mixed-case address accepted")
	}
}

func TestVerifierFailureLogsOnlyStableCategory(t *testing.T) {
	e := newEnv(t)
	const marker = "SYNTHETIC-UPSTREAM-MARKER-7f3a"
	_, msg := e.challenge(t, testAccount, "issue")
	e.verify = func() (bool, error) { return false, errors.New("rpc body echo " + marker) }
	rec := post(e.h.signup, signupBody(testAccount, msg, nil))
	if rec.Code != 500 {
		t.Fatalf("got %d", rec.Code)
	}
	if strings.Contains(e.logs.String(), marker) || strings.Contains(rec.Body.String(), marker) {
		t.Errorf("upstream error text leaked: logs=%q body=%q", e.logs.String(), rec.Body.String())
	}
	if !strings.Contains(e.logs.String(), "category=verifier_unavailable") {
		t.Errorf("category missing from logs: %q", e.logs.String())
	}
}

func TestStoreFailureLogsOnlyStableCategory(t *testing.T) {
	e := newEnv(t)
	const marker = "SYNTHETIC-DB-MARKER-91c2"
	e.h.store = failingStore{errors.New("pq: " + marker)}
	rec := post(e.h.challenge, fmt.Sprintf(`{"account":%q,"action":"issue"}`, testAccount))
	if rec.Code != 500 {
		t.Fatalf("got %d", rec.Code)
	}
	if strings.Contains(e.logs.String(), marker) || strings.Contains(rec.Body.String(), marker) {
		t.Errorf("DB error text leaked: logs=%q body=%q", e.logs.String(), rec.Body.String())
	}
	if !strings.Contains(e.logs.String(), "category=store_error") {
		t.Errorf("category missing from logs: %q", e.logs.String())
	}
}

// failingStore returns err from createChallenge.
type failingStore struct{ err error }

func (f failingStore) createChallenge(_ context.Context, _, _, _ string, _ time.Duration) (time.Time, error) {
	return time.Time{}, f.err
}

func (f failingStore) consumeChallenge(context.Context, string, string, string) (signupResult, error) {
	return signupResult{}, f.err
}
