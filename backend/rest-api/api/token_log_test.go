package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestTokenLookupLogsNoTokenMaterial checks that reading a token from the
// authorization header or the auth cookie returns the UUID but logs neither
// the header value, the decoded token nor the cookie value.
func TestTokenLookupLogsNoTokenMaterial(t *testing.T) {
	oldCfg, oldLog := config, writeLog
	config = map[string]string{"authorization_header_name": "Authorization", "auth_cookie_name": "fg_auth"}
	var logs bytes.Buffer
	writeLog = func(level, message, category string) { logs.WriteString(level + " " + message + "\n") }
	defer func() { config, writeLog = oldCfg, oldLog }()

	id := uuid.New()
	headerValue := base64.StdEncoding.EncodeToString([]byte(id.String()))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", headerValue)
	if got := _getTokenFromCookieOrHeader(httptest.NewRecorder(), req); got != id {
		t.Fatalf("header: got %s want %s", got, id)
	}

	cookieJSON, _ := json.Marshal(map[string]interface{}{"token": id, "validity": time.Now()})
	cookieValue := base64.StdEncoding.EncodeToString(cookieJSON)
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "fg_auth", Value: cookieValue})
	if got := _getTokenFromCookieOrHeader(httptest.NewRecorder(), req); got != id {
		t.Fatalf("cookie: got %s want %s", got, id)
	}

	for _, secret := range []string{id.String(), headerValue, cookieValue} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs contain %q:\n%s", secret, logs.String())
		}
	}
	if logs.Len() == 0 {
		t.Error("expected log output")
	}
}
