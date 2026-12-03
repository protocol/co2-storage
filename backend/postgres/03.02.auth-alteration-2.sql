-- Single-use signup challenges
--
-- A client asks the API for a challenge (account + action + random nonce),
-- signs the exact challenge message and sends the signature back. The
-- challenge is consumed in the same statement that issues or refreshes the
-- token, so one challenge yields at most one token response.
CREATE TABLE IF NOT EXISTS co2_storage_api.signup_challenges (
	"nonce" VARCHAR(64) PRIMARY KEY,
	"account" VARCHAR(255) NOT NULL,
	"action" VARCHAR(16) NOT NULL CHECK ("action" IN ('issue', 'refresh')),
	"expires_at" TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS signup_challenges_expires_at_idx ON co2_storage_api.signup_challenges ("expires_at");

-- Create a challenge; also removes expired challenges so the table stays small.
--DROP FUNCTION IF EXISTS co2_storage_api.create_signup_challenge(IN the_account VARCHAR(255), IN the_action VARCHAR(16), IN the_nonce VARCHAR(64), IN the_ttl_seconds INTEGER);
CREATE OR REPLACE FUNCTION co2_storage_api.create_signup_challenge(IN the_account VARCHAR(255), IN the_action VARCHAR(16), IN the_nonce VARCHAR(64), IN the_ttl_seconds INTEGER) RETURNS TIMESTAMPTZ AS $create_signup_challenge$
	DECLARE
		expires TIMESTAMPTZ DEFAULT NULL;
	BEGIN
		DELETE FROM co2_storage_api.signup_challenges WHERE "expires_at" <= now();
		expires = now() + make_interval(secs => the_ttl_seconds);
		INSERT INTO co2_storage_api.signup_challenges ("nonce", "account", "action", "expires_at")
			VALUES (the_nonce, LOWER(the_account), the_action, expires);
		RETURN expires;
	END;
$create_signup_challenge$ LANGUAGE plpgsql;

-- Consume a challenge and sign up in one transaction. The DELETE takes a row
-- lock, so of several concurrent calls with the same nonce exactly one deletes
-- the row; the others see no row and get signedup = FALSE. The advisory lock
-- serialises signups for one account (two first-time signups cannot insert two
-- account rows).
--DROP FUNCTION IF EXISTS co2_storage_api.signup_with_challenge(IN the_account VARCHAR(255), IN the_action VARCHAR(16), IN the_nonce VARCHAR(64));
CREATE OR REPLACE FUNCTION co2_storage_api.signup_with_challenge(IN the_account VARCHAR(255), IN the_action VARCHAR(16), IN the_nonce VARCHAR(64)) RETURNS co2_storage_api.response_signup AS $signup_with_challenge$
	DECLARE
		consumed VARCHAR(64) DEFAULT NULL;
		response co2_storage_api.response_signup;
	BEGIN
		DELETE FROM co2_storage_api.signup_challenges
			WHERE "nonce" = the_nonce AND "account" = LOWER(the_account)
				AND "action" = the_action AND "expires_at" > now()
			RETURNING "nonce" INTO consumed;
		IF (consumed IS NULL) THEN
			response.signedup = FALSE;
			RETURN response;
		END IF;
		PERFORM pg_advisory_xact_lock(hashtext(LOWER(the_account)));
		RETURN co2_storage_api.signup(the_account, the_action = 'refresh');
	END;
$signup_with_challenge$ LANGUAGE plpgsql;
