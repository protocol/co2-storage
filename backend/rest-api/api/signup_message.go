package api

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// signupMessageFormat is the text a client signs to request an API token: the
// signing account followed by the current unix time in seconds.
const signupMessageFormat = "Filecoin Green token request for %s at %d"

// signupMessageMaxSkew bounds how far the timestamp in a signup message may be
// from the server clock, in either direction.
const signupMessageMaxSkew = 300 * time.Second

// checkSignupMessage rejects a signed signup message that is empty, does not
// exactly match signupMessageFormat, names an account other than account
// (compared case-insensitively, as addresses may be checksummed or lower
// case), or carries a timestamp more than signupMessageMaxSkew away from now.
// This limits reuse of a captured signature to that window. Error texts
// contain no quotes so they can be embedded in the JSON error response.
func checkSignupMessage(message, account string, now time.Time) error {
	if message == "" {
		return errors.New("message is empty")
	}
	var signer string
	var ts int64
	if _, err := fmt.Sscanf(message, signupMessageFormat, &signer, &ts); err != nil ||
		fmt.Sprintf(signupMessageFormat, signer, ts) != message {
		return errors.New("message does not match the expected format")
	}
	if !strings.EqualFold(signer, account) {
		return errors.New("message names a different account")
	}
	if d := now.Sub(time.Unix(ts, 0)); d > signupMessageMaxSkew || d < -signupMessageMaxSkew {
		return errors.New("message timestamp is outside the allowed window")
	}
	return nil
}
