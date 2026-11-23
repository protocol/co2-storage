package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adgsm/co2-storage-rest-api/internal"
	"github.com/ethereum/go-ethereum/common"
)

const (
	testAccount  = "0x00000000000000000000000000000000000000Ab"
	testAccount2 = "0x00000000000000000000000000000000000000cD"
	testR        = "0x1111111111111111111111111111111111111111111111111111111111111111"
	testS        = "0x2222222222222222222222222222222222222222222222222222222222222222"
)

type fakeChallenge struct {
	account, action string
	expires         time.Time
}

// fakeStore mirrors the SQL: consume is delete-under-lock.
type fakeStore struct {
	mu     sync.Mutex
	rows   map[string]fakeChallenge
	now    time.Time
	tokens int
	calls  []string
}

func newFakeStore() *fakeStore {
	return &fakeStore{rows: map[string]fakeChallenge{}, now: time.Unix(1_700_000_000, 0)}
}

func (f *fakeStore) createChallenge(_ context.Context, account, action, nonce string, ttl time.Duration) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	exp := f.now.Add(ttl)
	f.rows[nonce] = fakeChallenge{strings.ToLower(account), action, exp}
	return exp, nil
}

func (f *fakeStore) consumeChallenge(_ context.Context, account, action, nonce string) (signupResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[nonce]
	if !ok || row.account != strings.ToLower(account) || row.action != action || !row.expires.After(f.now) {
		return signupResult{}, nil
	}
	delete(f.rows, nonce)
	f.tokens++
	f.calls = append(f.calls, action)
	var res signupResult
	res.Account = internal.NullString{}
	res.Account.String, res.Account.Valid = strings.ToLower(account), true
	res.Token.String, res.Token.Valid = fmt.Sprintf("token-%d", f.tokens), true
	v := f.now.Add(time.Hour)
	res.Validity = &v
	res.SignedUp = true
	return res, nil
}

func (f *fakeStore) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

type testEnv struct {
	store  *fakeStore
	h      signupHandler
	logs   *bytes.Buffer
	verify func() (bool, error)
}

var logMu sync.Mutex

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	e := &testEnv{store: newFakeStore(), logs: &bytes.Buffer{}}
	e.verify = func() (bool, error) { return true, nil }
	e.h = signupHandler{store: e.store, verify: func(common.Address, string, uint8, [32]byte, [32]byte) (bool, error) { return e.verify() }}
	old := writeLog
	writeLog = func(level, message, category string) {
		logMu.Lock()
		defer logMu.Unlock()
		e.logs.WriteString(level + " " + message + "\n")
	}
	t.Cleanup(func() { writeLog = old })
	return e
}

func post(h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	return rec
}

func (e *testEnv) challenge(t *testing.T, account, action string) (nonce, message string) {
	t.Helper()
	rec := post(e.h.challenge, fmt.Sprintf(`{"account":%q,"action":%q}`, account, action))
	if rec.Code != 200 {
		t.Fatalf("challenge status %d: %s", rec.Code, rec.Body.String())
	}
	var out struct{ Nonce, Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Nonce, out.Message
}

func signupBody(account, message string, refresh *bool) string {
	m := map[string]interface{}{"account": account, "message": message, "r": testR, "s": testS, "v": 27,
		"chainId": 1, "cid": "x", "method": "m", "signature": "0xabc", "verifyingContract": "0x0"}
	if refresh != nil {
		m["refresh"] = *refresh
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func boolp(b bool) *bool { return &b }

func TestSignupNormalIssuance(t *testing.T) {
	e := newEnv(t)
	_, msg := e.challenge(t, testAccount, "issue")
	rec := post(e.h.signup, signupBody(testAccount, msg, boolp(false)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"token":"token-1"`) || !strings.Contains(rec.Body.String(), `"signedup":true`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSignupNormalRefresh(t *testing.T) {
	e := newEnv(t)
	_, msg := e.challenge(t, testAccount, "refresh")
	rec := post(e.h.signup, signupBody(testAccount, msg, boolp(true)))
	if rec.Code != 200 || len(e.store.calls) != 1 || e.store.calls[0] != "refresh" {
		t.Fatalf("got %d %s calls=%v", rec.Code, rec.Body.String(), e.store.calls)
	}
	// legacy client without a refresh flag: the message action decides
	_, msg = e.challenge(t, testAccount, "issue")
	if rec := post(e.h.signup, signupBody(testAccount, msg, nil)); rec.Code != 200 || e.store.calls[1] != "issue" {
		t.Fatalf("got %d calls=%v", rec.Code, e.store.calls)
	}
}

func TestSignupExpiredChallenge(t *testing.T) {
	e := newEnv(t)
	_, msg := e.challenge(t, testAccount, "issue")
	e.store.advance(signupChallengeTTL + time.Second)
	if rec := post(e.h.signup, signupBody(testAccount, msg, nil)); rec.Code != 401 {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestSignupActionMismatch(t *testing.T) {
	e := newEnv(t)
	nonce, msg := e.challenge(t, testAccount, "issue")
	if rec := post(e.h.signup, signupBody(testAccount, msg, boolp(true))); rec.Code != 400 {
		t.Fatalf("refresh flag vs issue message: got %d", rec.Code)
	}
	// nonce reused across actions: stored as issue, message says refresh
	forged := signupMessage(strings.ToLower(testAccount), "refresh", nonce)
	if rec := post(e.h.signup, signupBody(testAccount, forged, boolp(true))); rec.Code != 401 {
		t.Fatalf("forged action: got %d", rec.Code)
	}
	// the genuine challenge is still usable: a failed attempt must not burn it
	if rec := post(e.h.signup, signupBody(testAccount, msg, boolp(false))); rec.Code != 200 {
		t.Fatalf("genuine: got %d", rec.Code)
	}
}

func TestSignupWrongAccount(t *testing.T) {
	e := newEnv(t)
	_, msg := e.challenge(t, testAccount, "issue")
	if rec := post(e.h.signup, signupBody(testAccount2, msg, nil)); rec.Code != 400 {
		t.Fatalf("message account != request account: got %d", rec.Code)
	}
	forged := strings.Replace(msg, strings.ToLower(testAccount), strings.ToLower(testAccount2), 1)
	if rec := post(e.h.signup, signupBody(testAccount2, forged, nil)); rec.Code != 401 {
		t.Fatalf("challenge of A used by B: got %d", rec.Code)
	}
}

func TestSignupReplayRejected(t *testing.T) {
	e := newEnv(t)
	_, msg := e.challenge(t, testAccount, "issue")
	body := signupBody(testAccount, msg, nil)
	if rec := post(e.h.signup, body); rec.Code != 200 {
		t.Fatalf("first: %d", rec.Code)
	}
	if rec := post(e.h.signup, body); rec.Code != 401 {
		t.Fatalf("replay: %d", rec.Code)
	}
}

func TestSignupConcurrentConsumption(t *testing.T) {
	e := newEnv(t)
	_, msg := e.challenge(t, testAccount, "issue")
	body := signupBody(testAccount, msg, nil)
	var wg sync.WaitGroup
	codes := make(chan int, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- post(e.h.signup, body).Code
		}()
	}
	wg.Wait()
	close(codes)
	ok, denied := 0, 0
	for c := range codes {
		switch c {
		case 200:
			ok++
		case 401:
			denied++
		}
	}
	if ok != 1 || denied != 19 {
		t.Fatalf("ok=%d denied=%d", ok, denied)
	}
}

func TestSignupRejectsMalformed(t *testing.T) {
	e := newEnv(t)
	_, msg := e.challenge(t, testAccount, "issue")
	withField := func(k string, v interface{}) string {
		var m map[string]interface{}
		json.Unmarshal([]byte(signupBody(testAccount, msg, nil)), &m)
		m[k] = v
		b, _ := json.Marshal(m)
		return string(b)
	}
	cases := map[string]string{
		"bad json":       `{"account":`,
		"short r":        withField("r", "0x1234"),
		"short s":        withField("s", "0x1234"),
		"non-hex r":      withField("r", "0x"+strings.Repeat("zz", 32)),
		"no 0x s":        withField("s", strings.Repeat("22", 32)),
		"bad v":          withField("v", 29),
		"bad v zero+2":   withField("v", 2),
		"bad message":    withField("message", "Filecoin Green token request"),
		"trailing text":  withField("message", msg+"\n"),
		"empty message":  withField("message", ""),
		"empty body":     ``,
		"account in msg": withField("account", "nope"),
	}
	for name, body := range cases {
		if rec := post(e.h.signup, body); rec.Code != 400 {
			t.Errorf("%s: got %d %s", name, rec.Code, rec.Body.String())
		}
	}
	for name, body := range map[string]string{
		"bad json":    `[`,
		"bad account": `{"account":"0x12","action":"issue"}`,
		"bad action":  fmt.Sprintf(`{"account":%q,"action":"delete"}`, testAccount),
		"no action":   fmt.Sprintf(`{"account":%q}`, testAccount),
	} {
		if rec := post(e.h.challenge, body); rec.Code != 400 {
			t.Errorf("challenge %s: got %d", name, rec.Code)
		}
	}
}

func TestSignupLogsContainNoSignatureMaterial(t *testing.T) {
	e := newEnv(t)
	nonce, msg := e.challenge(t, testAccount, "issue")
	secrets := []string{testR, testS, testR[2:], testS[2:], testR[2:] + testS[2:], msg, nonce, "0xabc"}
	var responses []string
	run := func(body string) { responses = append(responses, post(e.h.signup, body).Body.String()) }

	run(signupBody(testAccount, msg, nil)) // success
	_, msg2 := e.challenge(t, testAccount, "issue")
	secrets = append(secrets, msg2)
	e.verify = func() (bool, error) { return false, nil }
	run(signupBody(testAccount, msg2, nil)) // bad signature
	e.verify = func() (bool, error) { return false, errors.New("rpc down") }
	run(signupBody(testAccount, msg2, nil)) // verifier error
	e.verify = func() (bool, error) { return true, nil }
	run(signupBody(testAccount, msg2, nil)) // consumed fine
	run(signupBody(testAccount, msg2, nil)) // replay
	run(`{"r":"` + testR + `","s":"` + testS + `",`)
	run(`{"account":"` + testAccount + `","message":"` + strings.ReplaceAll(msg, "\n", `\n`) + `","r":"0x12","s":"` + testS + `","v":27}`)
	run(`{"account":"` + testAccount + `","message":"` + strings.ReplaceAll(msg, "\n", `\n`) + `","r":"0x` + strings.Repeat("zz", 32) + `","s":"` + testS + `","v":27}`)

	all := e.logs.String() + strings.Join(responses, "\n")
	for _, s := range secrets {
		if strings.Contains(all, s) {
			t.Errorf("logs/responses contain %q", s)
		}
	}
	if e.logs.Len() == 0 {
		t.Error("expected some log output")
	}
}

func TestChallengeMessageRoundTrip(t *testing.T) {
	nonce, err := newNonce()
	if err != nil || len(nonce) != 64 {
		t.Fatalf("nonce %q %v", nonce, err)
	}
	acc, act, n, ok := parseSignupMessage(signupMessage(testAccount, "refresh", nonce))
	if !ok || acc != testAccount || act != "refresh" || n != nonce {
		t.Fatalf("round trip: %q %q %q %v", acc, act, n, ok)
	}
	if _, _, _, ok := parseSignupMessage(signupMessage(testAccount, "issue", strings.ToUpper(nonce))); ok {
		t.Fatal("upper-case nonce must not parse")
	}
}

func TestVerifierErrorRedactsRPCProvider(t *testing.T) {
	old := rpcProvider
	rpcProvider = "https://rpc.example.com/v1/secret-key"
	defer func() { rpcProvider = old }()
	got := redactRPC(errors.New("dial " + rpcProvider + ": refused"))
	if strings.Contains(got, "secret-key") || !strings.Contains(got, "<rpc-provider>") {
		t.Fatalf("not redacted: %s", got)
	}
	// real code path: unreachable provider must not leak the URL
	rpcProvider = "http://127.0.0.1:1/v1/secret-key"
	if _, err := contractSignatureVerifier(common.Address{}, "m", 27, [32]byte{}, [32]byte{}); err == nil || strings.Contains(err.Error(), "secret-key") {
		t.Fatalf("verifier error leaks provider: %v", err)
	}
}
