package api

import (
	"fmt"
	"testing"
	"time"
)

func TestCheckSignupMessage(t *testing.T) {
	const account = "0xAbC0000000000000000000000000000000000001"
	now := time.Unix(1700000000, 0)
	msg := func(acc string, ts int64) string { return fmt.Sprintf(signupMessageFormat, acc, ts) }

	for _, m := range []string{
		msg(account, now.Unix()),
		msg("0xabc0000000000000000000000000000000000001", now.Unix()-300),
		msg(account, now.Unix()+300),
	} {
		if err := checkSignupMessage(m, account, now); err != nil {
			t.Errorf("checkSignupMessage(%q) = %v; want nil", m, err)
		}
	}

	for _, m := range []string{
		"",
		"bafyexamplecid",
		"Filecoin Green token request made on 2023-11-14T22:13:20.000Z",
		msg(account, now.Unix()) + " ",
		msg(account, now.Unix()) + "0",
		"Filecoin Green token request for " + account + " at +1700000000",
		msg("0x0000000000000000000000000000000000000002", now.Unix()),
		msg(account, now.Unix()-301),
		msg(account, now.Unix()+301),
	} {
		if err := checkSignupMessage(m, account, now); err == nil {
			t.Errorf("checkSignupMessage(%q) = nil; want error", m)
		}
	}
}
