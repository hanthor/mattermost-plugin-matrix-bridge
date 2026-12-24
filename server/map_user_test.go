package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mattermost/mattermost-plugin-matrix-bridge/server/matrix"
)

func TestTheBridgeOnlyActsForAccountsItsRegistrationCovers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer as-token", r.Header.Get("Authorization"))
		if r.URL.Query().Get("user_id") != "@covered:hs" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errcode":"M_FORBIDDEN","error":"Application service cannot masquerade as this user"}`))
			return
		}
		_, _ = w.Write([]byte(`{"user_id":"@covered:hs"}`))
	}))
	defer srv.Close()
	client := matrix.NewClientWithLoggerAndRateLimit(srv.URL, "as-token", "remote", &testLogger{t: t}, matrix.RateLimitConfig{})
	assert.True(t, client.CanActAs("@covered:hs"))
	assert.False(t, client.CanActAs("@someone:hs"))
}
