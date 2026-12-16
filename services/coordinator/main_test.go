package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func requestJSON(t *testing.T, handler http.Handler, method, path string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &payload)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}

func createTestSession(t *testing.T, handler http.Handler, visibility string, maxPlayers int) (string, string) {
	t.Helper()
	res := requestJSON(t, handler, http.MethodPost, "/v1/sessions", map[string]any{
		"game_id": "0100000000010000",
		"game_title": "Test Game",
		"platform": "switch",
		"host_name": "Host",
		"visibility": visibility,
		"max_players": maxPlayers,
	}, "")
	if res.Code != http.StatusCreated {
		t.Fatalf("create session: status=%d body=%s", res.Code, res.Body.String())
	}
	var result struct {
		Session  publicSession `json:"session"`
		HostToken string       `json:"host_token"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.HostToken == "" || !codePattern.MatchString(result.Session.Code) {
		t.Fatalf("invalid create response: %+v", result)
	}
	return result.Session.Code, result.HostToken
}

func TestHealthAndSessionLifecycle(t *testing.T) {
	handler := newServer()
	health := requestJSON(t, handler, http.MethodGet, "/v1/health", nil, "")
	if health.Code != http.StatusOK {
		t.Fatalf("health status=%d", health.Code)
	}

	code, hostToken := createTestSession(t, handler, "public", 4)
	list := requestJSON(t, handler, http.MethodGet, "/v1/sessions", nil, "")
	if list.Code != http.StatusOK || !bytes.Contains(list.Body.Bytes(), []byte(code)) {
		t.Fatalf("public session missing: status=%d body=%s", list.Code, list.Body.String())
	}

	join := requestJSON(t, handler, http.MethodPost, "/v1/sessions/"+code+"/members", map[string]string{"name": "Guest"}, "")
	if join.Code != http.StatusCreated {
		t.Fatalf("join status=%d body=%s", join.Code, join.Body.String())
	}
	var joined struct {
		MemberToken string `json:"member_token"`
		MemberID string `json:"member_id"`
	}
	if err := json.Unmarshal(join.Body.Bytes(), &joined); err != nil {
		t.Fatal(err)
	}
	if joined.MemberToken == "" || joined.MemberID == "" {
		t.Fatal("join did not issue member credentials")
	}

	heartbeat := requestJSON(t, handler, http.MethodPost, "/v1/sessions/"+code+"/heartbeat", nil, joined.MemberToken)
	if heartbeat.Code != http.StatusOK {
		t.Fatalf("heartbeat status=%d body=%s", heartbeat.Code, heartbeat.Body.String())
	}

	leave := requestJSON(t, handler, http.MethodDelete, "/v1/sessions/"+code+"/members/me", nil, joined.MemberToken)
	if leave.Code != http.StatusNoContent {
		t.Fatalf("leave status=%d body=%s", leave.Code, leave.Body.String())
	}

	close := requestJSON(t, handler, http.MethodDelete, "/v1/sessions/"+code, nil, hostToken)
	if close.Code != http.StatusNoContent {
		t.Fatalf("host close status=%d body=%s", close.Code, close.Body.String())
	}
	get := requestJSON(t, handler, http.MethodGet, "/v1/sessions/"+code, nil, "")
	if get.Code != http.StatusNotFound {
		t.Fatalf("closed session still exists: %d", get.Code)
	}
}

func TestPrivateSessionsAreNotListed(t *testing.T) {
	handler := newServer()
	code, _ := createTestSession(t, handler, "private", 4)
	list := requestJSON(t, handler, http.MethodGet, "/v1/sessions", nil, "")
	if list.Code != http.StatusOK {
		t.Fatalf("list status=%d", list.Code)
	}
	if bytes.Contains(list.Body.Bytes(), []byte(code)) {
		t.Fatalf("private session leaked into public listing: %s", list.Body.String())
	}
	if get := requestJSON(t, handler, http.MethodGet, "/v1/sessions/"+code, nil, ""); get.Code != http.StatusOK {
		t.Fatalf("invite-code lookup should work: %d", get.Code)
	}
}

func TestCapacityAndHostAuthorization(t *testing.T) {
	handler := newServer()
	code, hostToken := createTestSession(t, handler, "public", 2)
	first := requestJSON(t, handler, http.MethodPost, "/v1/sessions/"+code+"/members", map[string]string{"name": "Guest"}, "")
	if first.Code != http.StatusCreated {
		t.Fatalf("first guest status=%d", first.Code)
	}
	second := requestJSON(t, handler, http.MethodPost, "/v1/sessions/"+code+"/members", map[string]string{"name": "Guest2"}, "")
	if second.Code != http.StatusConflict {
		t.Fatalf("expected full room conflict, got %d", second.Code)
	}
	wrongHost := requestJSON(t, handler, http.MethodDelete, "/v1/sessions/"+code, nil, "not-the-host")
	if wrongHost.Code != http.StatusForbidden {
		t.Fatalf("expected host-only denial, got %d", wrongHost.Code)
	}
	if hostToken == "" {
		t.Fatal("host token unexpectedly empty")
	}
}

func TestExpiredSessionsAreRemoved(t *testing.T) {
	handler := newServer()
	s := handler.(*server).store
	code, _ := createTestSession(t, handler, "public", 4)
	s.mu.Lock()
	s.now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	s.mu.Unlock()
	res := requestJSON(t, handler, http.MethodGet, "/v1/sessions/"+code, nil, "")
	if res.Code != http.StatusNotFound {
		t.Fatalf("expired session status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestMalformedRequestsAreRejected(t *testing.T) {
	handler := newServer()
	res := requestJSON(t, handler, http.MethodPost, "/v1/sessions", map[string]any{
		"game_id": "", "game_title": "Game", "platform": "switch", "host_name": "Host",
	}, "")
	if res.Code != http.StatusBadRequest {
		t.Fatalf("invalid session accepted: %d", res.Code)
	}
	badCode := requestJSON(t, handler, http.MethodGet, "/v1/sessions/ABC-123", nil, "")
	if badCode.Code != http.StatusNotFound {
		t.Fatalf("invalid code status=%d", badCode.Code)
	}
}
