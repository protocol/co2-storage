package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/adgsm/co2-storage-rest-api/internal"
	"github.com/chenzhijie/go-web3"
	"github.com/ethereum/go-ethereum/common"
)

// writeLog is the log sink for the signup handlers. It is a package variable
// so tests can capture output (internal.WriteLog needs a config file).
var writeLog = internal.WriteLog

// signupChallengeTTL is how long a server-issued challenge stays valid.
const signupChallengeTTL = 5 * time.Minute

// Challenge actions: token issuance and token refresh.
const (
	actionIssue   = "issue"
	actionRefresh = "refresh"
)

var (
	signupMessageRe = regexp.MustCompile(`^Filecoin Green token request\nAccount: (0x[0-9a-fA-F]{40})\nAction: (issue|refresh)\nNonce: ([0-9a-f]{64})$`)
	accountRe       = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)
	sigPartRe       = regexp.MustCompile(`^0x[0-9a-fA-F]{64}$`)
)

// signupMessage builds the exact text a client signs for a challenge. It binds
// the account, the intended action and the server nonce. No side effects.
func signupMessage(account, action, nonce string) string {
	return fmt.Sprintf("Filecoin Green token request\nAccount: %s\nAction: %s\nNonce: %s", account, action, nonce)
}

// parseSignupMessage strictly parses a challenge message produced by
// signupMessage. ok is false for any other text (extra whitespace, wrong
// casing of the keywords, short nonce, ...).
func parseSignupMessage(message string) (account, action, nonce string, ok bool) {
	m := signupMessageRe.FindStringSubmatch(message)
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

// newNonce returns 32 random bytes from crypto/rand as 64 lower-case hex
// characters. It returns an error only if the system random source fails.
func newNonce() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// signupResult is the outcome of consuming a challenge. SignedUp is false (and
// Token invalid) when the challenge did not exist, was expired, was already
// used or did not match the account and action.
type signupResult struct {
	Account  internal.NullString `json:"account"`
	SignedUp bool                `json:"signedup"`
	Token    internal.NullString `json:"token"`
	Validity *time.Time          `json:"validity"`
}

// signupStore persists challenges. consumeChallenge must be atomic: for one
// nonce at most one call may return SignedUp = true.
type signupStore interface {
	// createChallenge stores a challenge valid for ttl and returns its expiry.
	createChallenge(ctx context.Context, account, action, nonce string, ttl time.Duration) (time.Time, error)
	// consumeChallenge deletes the matching challenge and, only if it existed
	// and had not expired, issues (action issue) or refreshes (action refresh)
	// the account token in the same transaction.
	consumeChallenge(ctx context.Context, account, action, nonce string) (signupResult, error)
}

// pgSignupStore is the PostgreSQL signupStore; it uses the global db pool.
type pgSignupStore struct{}

// createChallenge calls co2_storage_api.create_signup_challenge, which also
// purges expired challenges. A duplicate nonce returns the database error.
func (pgSignupStore) createChallenge(ctx context.Context, account, action, nonce string, ttl time.Duration) (time.Time, error) {
	var expires time.Time
	err := db.QueryRow(ctx, "select co2_storage_api.create_signup_challenge($1, $2, $3, $4);",
		account, action, nonce, int(ttl.Seconds())).Scan(&expires)
	return expires, err
}

// consumeChallenge calls co2_storage_api.signup_with_challenge. When the
// challenge is not consumed the token columns are NULL and SignedUp is false.
func (pgSignupStore) consumeChallenge(ctx context.Context, account, action, nonce string) (signupResult, error) {
	var res signupResult
	var signedUp *bool
	err := db.QueryRow(ctx, "select * from co2_storage_api.signup_with_challenge($1, $2, $3);",
		account, action, nonce).Scan(&res.Account, &signedUp, &res.Token, &res.Validity)
	res.SignedUp = signedUp != nil && *signedUp
	return res, err
}

// signatureVerifier checks that v, r, s sign message for account.
type signatureVerifier func(account common.Address, message string, v uint8, r, s [32]byte) (bool, error)

// errVerifierUnavailable is the only error contractSignatureVerifier returns.
// Upstream RPC errors can echo the provider URL or response bodies (including
// signing data), so their text is never kept, logged or returned.
var errVerifierUnavailable = errors.New("verifier_unavailable")

// validAccount reports whether s is a 0x-prefixed 40-hex-digit address, in any
// case or checksum form, other than the zero address. The zero address is
// refused because a failed signature recovery can yield it. Both endpoints
// validate accounts through this function.
func validAccount(s string) bool {
	return accountRe.MatchString(s) && common.HexToAddress(s) != (common.Address{})
}

// contractSignatureVerifier verifies the signature with the on-chain
// verifySignature contract. Any failure returns errVerifierUnavailable.
func contractSignatureVerifier(account common.Address, message string, v uint8, r, s [32]byte) (bool, error) {
	w3, err := web3.NewWeb3(rpcProvider)
	if err != nil {
		return false, errVerifierUnavailable
	}
	w3.Eth.SetChainId(1)
	contract, err := w3.Eth.NewContract(config["verifying_message_signature_contract_abi"], config["verifying_message_signature_contract_address"])
	if err != nil {
		return false, errVerifierUnavailable
	}
	out, err := contract.Call("verifySignature", account, message, v, r, s)
	if err != nil {
		return false, errVerifierUnavailable
	}
	ok, isBool := out.(bool)
	if !isBool {
		return false, errVerifierUnavailable
	}
	return ok, nil
}

// signupHandler serves the challenge and signup endpoints.
type signupHandler struct {
	store  signupStore
	verify signatureVerifier
}

// writeJSONError writes {"message": msg} with the given status. msg is
// marshalled, never interpolated into JSON by hand.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	b, _ := json.Marshal(map[string]string{"message": msg})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
}

// challenge handles POST /signup-challenge. It validates the account and
// action and stores a fresh random challenge. Bad input gets 400 without
// echoing the body; store failures get a generic 500.
func (h signupHandler) challenge(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Account string `json:"account"`
		Action  string `json:"action"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeLog("info", "Signup challenge request is not valid JSON.", "api")
		writeJSONError(w, http.StatusBadRequest, "Request body is not valid JSON.")
		return
	}
	if !validAccount(req.Account) {
		writeJSONError(w, http.StatusBadRequest, "Account is not a valid address.")
		return
	}
	if req.Action != actionIssue && req.Action != actionRefresh {
		writeJSONError(w, http.StatusBadRequest, "Action must be issue or refresh.")
		return
	}
	account := strings.ToLower(req.Account)
	nonce, err := newNonce()
	if err != nil {
		writeLog("error", "Cannot create signup challenge nonce.", "api")
		writeJSONError(w, http.StatusInternalServerError, "Cannot create the signup challenge.")
		return
	}
	expires, err := h.store.createChallenge(r.Context(), account, req.Action, nonce, signupChallengeTTL)
	if err != nil {
		writeLog("error", fmt.Sprintf("Cannot store signup challenge for %s. (category=store_error)", account), "api")
		writeJSONError(w, http.StatusInternalServerError, "Cannot create the signup challenge.")
		return
	}
	b, _ := json.Marshal(map[string]interface{}{
		"nonce":   nonce,
		"message": signupMessage(account, req.Action, nonce),
		"expires": expires,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

// signup handles POST /signup. The signature is verified before the challenge
// is consumed, so a caller without a valid signature cannot burn someone
// else's challenge. Consumption and token issuance/refresh are one atomic
// store call. Nothing derived from the signature, message or nonce is logged
// or returned in errors.
func (h signupHandler) signup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Account string `json:"account"`
		Message string `json:"message"`
		R       string `json:"r"`
		S       string `json:"s"`
		V       int    `json:"v"`
		Refresh *bool  `json:"refresh"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 65536)).Decode(&req); err != nil {
		writeLog("info", "Signup request is not valid JSON.", "api")
		writeJSONError(w, http.StatusBadRequest, "Request body is not valid JSON.")
		return
	}
	msgAccount, action, nonce, ok := parseSignupMessage(req.Message)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "Message is not a signup challenge message.")
		return
	}
	if !validAccount(msgAccount) {
		writeJSONError(w, http.StatusBadRequest, "Account is not a valid address.")
		return
	}
	if !strings.EqualFold(msgAccount, req.Account) {
		writeJSONError(w, http.StatusBadRequest, "Message names a different account.")
		return
	}
	if req.Refresh != nil && *req.Refresh != (action == actionRefresh) {
		writeJSONError(w, http.StatusBadRequest, "Refresh flag does not match the message action.")
		return
	}
	if !sigPartRe.MatchString(req.R) || !sigPartRe.MatchString(req.S) {
		writeJSONError(w, http.StatusBadRequest, "Signature is malformed.")
		return
	}
	if req.V != 0 && req.V != 1 && req.V != 27 && req.V != 28 {
		writeJSONError(w, http.StatusBadRequest, "Signature is malformed.")
		return
	}
	var r32, s32 [32]byte
	rb, _ := hex.DecodeString(req.R[2:])
	sb, _ := hex.DecodeString(req.S[2:])
	copy(r32[:], rb)
	copy(s32[:], sb)
	account := strings.ToLower(req.Account)

	verified, err := h.verify(common.HexToAddress(req.Account), req.Message, uint8(req.V), r32, s32)
	if err != nil {
		writeLog("error", fmt.Sprintf("Signature verification unavailable for %s. (category=verifier_unavailable)", account), "api")
		writeJSONError(w, http.StatusInternalServerError, "Signature verification is unavailable.")
		return
	}
	if !verified {
		writeLog("info", fmt.Sprintf("Signature verification failed for %s.", account), "api")
		writeJSONError(w, http.StatusUnauthorized, "Signature verification failed.")
		return
	}

	res, err := h.store.consumeChallenge(r.Context(), account, action, nonce)
	if err != nil {
		writeLog("error", fmt.Sprintf("Cannot consume signup challenge for %s.", account), "api")
		writeJSONError(w, http.StatusInternalServerError, "Cannot complete the signup.")
		return
	}
	if !res.SignedUp {
		writeLog("info", fmt.Sprintf("Signup challenge rejected for %s.", account), "api")
		writeJSONError(w, http.StatusUnauthorized, "The signup challenge is invalid, expired or already used.")
		return
	}
	var validity time.Time
	if res.Validity != nil {
		validity = *res.Validity
	}
	b, err := json.Marshal(map[string]interface{}{
		"account":  res.Account,
		"signedup": res.SignedUp,
		"token":    res.Token,
		"validity": validity,
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Cannot complete the signup.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}
