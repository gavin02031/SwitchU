package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	sessionTTL = 2 * time.Minute
	memberTTL  = 75 * time.Second
	maxBody    = 8 << 10
)

var (
	codeLetters = []byte("ABCDEFGHJKLMNPQRSTUVWXYZ")
	codeDigits  = []byte("23456789")
	codePattern = regexp.MustCompile(`^[A-Z]{3}-[2-9]{3}$`)
)

type publicMember struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	JoinedAt  time.Time `json:"joined_at"`
	LastSeen  time.Time `json:"-"`
	tokenHash string
}

type publicSession struct {
	Code       string         `json:"code"`
	GameID     string         `json:"game_id"`
	GameTitle  string         `json:"game_title"`
	Platform   string         `json:"platform"`
	HostName   string         `json:"host_name"`
	Visibility string         `json:"visibility"`
	Players    int            `json:"players"`
	MaxPlayers int            `json:"max_players"`
	Ready      bool           `json:"ready"`
	CreatedAt  time.Time      `json:"created_at"`
	ExpiresAt  time.Time      `json:"expires_at"`
	Members    []publicMember `json:"members"`
}

type sessionRecord struct {
	publicSession
	hostTokenHash string
	hostMemberID  string
	members       map[string]*publicMember
}

type store struct {
	mu       sync.Mutex
	sessions map[string]*sessionRecord
	now      func() time.Time
}

func newStore() *store {
	return &store{sessions: make(map[string]*sessionRecord), now: time.Now}
}

func (s *store) pruneLocked() {
	now := s.now()
	for code, room := range s.sessions {
		for id, member := range room.members {
			if now.Sub(member.LastSeen) > memberTTL {
				delete(room.members, id)
			}
		}
		if now.After(room.ExpiresAt) {
			delete(s.sessions, code)
			continue
		}
		room.Players = len(room.members)
		room.Members = room.Members[:0]
		for _, member := range room.members {
			copy := *member
			copy.tokenHash = ""
			room.Members = append(room.Members, copy)
		}
		sort.Slice(room.Members, func(i, j int) bool {
			return room.Members[i].JoinedAt.Before(room.Members[j].JoinedAt)
		})
	}
}

func randomHex(bytes int) (string, error) {
	value := make([]byte, bytes)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func secureEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *store) newCodeLocked() (string, error) {
	for attempt := 0; attempt < 16; attempt++ {
		raw := make([]byte, 6)
		if _, err := rand.Read(raw); err != nil {
			return "", err
		}
		code := string([]byte{
			codeLetters[int(raw[0])%len(codeLetters)],
			codeLetters[int(raw[1])%len(codeLetters)],
			codeLetters[int(raw[2])%len(codeLetters)],
			'-',
			codeDigits[int(raw[3])%len(codeDigits)],
			codeDigits[int(raw[4])%len(codeDigits)],
			codeDigits[int(raw[5])%len(codeDigits)],
		})
		if _, exists := s.sessions[code]; !exists {
			return code, nil
		}
	}
	return "", errors.New("could not allocate a unique session code")
}

func (s *store) snapshotLocked(room *sessionRecord) publicSession {
	out := room.publicSession
	out.Players = len(room.members)
	out.Members = make([]publicMember, 0, len(room.members))
	for _, member := range room.members {
		copy := *member
		copy.tokenHash = ""
		out.Members = append(out.Members, copy)
	}
	sort.Slice(out.Members, func(i, j int) bool {
		return out.Members[i].JoinedAt.Before(out.Members[j].JoinedAt)
	})
	return out
}

type server struct{ store *store }

func newServer() *server { return &server{store: newStore()} }

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/v1/") {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/"), "/")
	if path == "health" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "switchu-coordinator", "api": 1})
		return
	}
	if path == "sessions" {
		switch r.Method {
		case http.MethodGet:
			s.listSessions(w)
		case http.MethodPost:
			s.createSession(w, r)
		default:
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		}
		return
	}
	parts := strings.Split(path, "/")
	if len(parts) < 2 || parts[0] != "sessions" {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	code := normalizeCode(parts[1])
	if !codePattern.MatchString(code) {
		writeError(w, http.StatusNotFound, "session_not_found")
		return
	}
	switch {
	case len(parts) == 2 && r.Method == http.MethodGet:
		s.getSession(w, code)
	case len(parts) == 2 && r.Method == http.MethodDelete:
		s.deleteSession(w, r, code)
	case len(parts) == 3 && parts[2] == "members" && r.Method == http.MethodPost:
		s.joinSession(w, r, code)
	case len(parts) == 4 && parts[2] == "members" && parts[3] == "me" && r.Method == http.MethodDelete:
		s.leaveSession(w, r, code)
	case len(parts) == 3 && parts[2] == "heartbeat" && r.Method == http.MethodPost:
		s.heartbeat(w, r, code)
	default:
		writeError(w, http.StatusNotFound, "not_found")
	}
}

func normalizeCode(value string) string {
	value = strings.ToUpper(strings.TrimSpace(value))
	value = strings.ReplaceAll(value, "-", "")
	if len(value) != 6 {
		return value
	}
	return value[:3] + "-" + value[3:]
}

func decodeBody(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func bearerToken(r *http.Request) string {
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(value) < 8 || !strings.EqualFold(value[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(value[7:])
}

func (s *server) listSessions(w http.ResponseWriter) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	s.store.pruneLocked()
	out := make([]publicSession, 0, len(s.store.sessions))
	for _, room := range s.store.sessions {
		if room.Visibility == "public" {
			out = append(out, s.store.snapshotLocked(room))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

func (s *server) createSession(w http.ResponseWriter, r *http.Request) {
	var request struct {
		GameID     string `json:"game_id"`
		GameTitle  string `json:"game_title"`
		Platform   string `json:"platform"`
		HostName   string `json:"host_name"`
		Visibility string `json:"visibility"`
		MaxPlayers int    `json:"max_players"`
	}
	if !decodeBody(w, r, &request) {
		return
	}
	request.GameID = strings.TrimSpace(request.GameID)
	request.GameTitle = strings.TrimSpace(request.GameTitle)
	request.Platform = strings.TrimSpace(request.Platform)
	request.HostName = strings.TrimSpace(request.HostName)
	if request.GameID == "" || len(request.GameID) > 64 || request.GameTitle == "" || len(request.GameTitle) > 100 ||
		request.Platform != "switch" || request.HostName == "" || len(request.HostName) > 32 {
		writeError(w, http.StatusBadRequest, "invalid_session")
		return
	}
	if request.Visibility == "" {
		request.Visibility = "private"
	}
	if request.Visibility != "private" && request.Visibility != "public" {
		writeError(w, http.StatusBadRequest, "invalid_visibility")
		return
	}
	if request.MaxPlayers == 0 {
		request.MaxPlayers = 8
	}
	if request.MaxPlayers < 2 || request.MaxPlayers > 16 {
		writeError(w, http.StatusBadRequest, "invalid_player_limit")
		return
	}
	hostToken, err := randomHex(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "random_unavailable")
		return
	}
	memberToken, err := randomHex(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "random_unavailable")
		return
	}
	memberID, err := randomHex(8)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "random_unavailable")
		return
	}

	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	s.store.pruneLocked()
	code, err := s.store.newCodeLocked()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "code_unavailable")
		return
	}
	now := s.store.now()
	host := &publicMember{ID: memberID, Name: request.HostName, JoinedAt: now, LastSeen: now, tokenHash: tokenHash(memberToken)}
	room := &sessionRecord{
		publicSession: publicSession{
			Code: code, GameID: request.GameID, GameTitle: request.GameTitle,
			Platform: request.Platform, HostName: request.HostName,
			Visibility: request.Visibility, MaxPlayers: request.MaxPlayers,
			Ready: false, CreatedAt: now, ExpiresAt: now.Add(sessionTTL),
		},
		hostTokenHash: tokenHash(hostToken), hostMemberID: memberID,
		members: map[string]*publicMember{memberID: host},
	}
	s.store.sessions[code] = room
	writeJSON(w, http.StatusCreated, map[string]any{
		"session": s.store.snapshotLocked(room),
		"host_token": hostToken,
		"member_token": memberToken,
		"member_id": memberID,
	})
}

func (s *server) getSession(w http.ResponseWriter, code string) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	s.store.pruneLocked()
	room := s.store.sessions[code]
	if room == nil {
		writeError(w, http.StatusNotFound, "session_not_found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": s.store.snapshotLocked(room)})
}

func (s *server) joinSession(w http.ResponseWriter, r *http.Request, code string) {
	var request struct {
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &request) {
		return
	}
	request.Name = strings.TrimSpace(request.Name)
	if request.Name == "" || len(request.Name) > 32 {
		writeError(w, http.StatusBadRequest, "invalid_name")
		return
	}
	token, err := randomHex(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "random_unavailable")
		return
	}
	id, err := randomHex(8)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "random_unavailable")
		return
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	s.store.pruneLocked()
	room := s.store.sessions[code]
	if room == nil {
		writeError(w, http.StatusNotFound, "session_not_found")
		return
	}
	if len(room.members) >= room.MaxPlayers {
		writeError(w, http.StatusConflict, "session_full")
		return
	}
	now := s.store.now()
	room.members[id] = &publicMember{ID: id, Name: request.Name, JoinedAt: now, LastSeen: now, tokenHash: tokenHash(token)}
	room.Players = len(room.members)
	writeJSON(w, http.StatusCreated, map[string]any{
		"session": s.store.snapshotLocked(room),
		"member_token": token,
		"member_id": id,
	})
}

func (s *server) leaveSession(w http.ResponseWriter, r *http.Request, code string) {
	token := bearerToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	s.store.pruneLocked()
	room := s.store.sessions[code]
	if room == nil {
		writeError(w, http.StatusNotFound, "session_not_found")
		return
	}
	hash := tokenHash(token)
	for id, member := range room.members {
		if secureEqual(member.tokenHash, hash) {
			delete(room.members, id)
			room.Players = len(room.members)
			if id == room.hostMemberID {
				delete(s.store.sessions, code)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	writeError(w, http.StatusUnauthorized, "unauthorized")
}

func (s *server) heartbeat(w http.ResponseWriter, r *http.Request, code string) {
	token := bearerToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	s.store.pruneLocked()
	room := s.store.sessions[code]
	if room == nil {
		writeError(w, http.StatusNotFound, "session_not_found")
		return
	}
	hash := tokenHash(token)
	for _, member := range room.members {
		if secureEqual(member.tokenHash, hash) {
			now := s.store.now()
			member.LastSeen = now
			if member.ID == room.hostMemberID {
				room.ExpiresAt = now.Add(sessionTTL)
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "players": len(room.members), "expires_at": room.ExpiresAt})
			return
		}
	}
	writeError(w, http.StatusUnauthorized, "unauthorized")
}

func (s *server) deleteSession(w http.ResponseWriter, r *http.Request, code string) {
	token := bearerToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	s.store.pruneLocked()
	room := s.store.sessions[code]
	if room == nil {
		writeError(w, http.StatusNotFound, "session_not_found")
		return
	}
	if !secureEqual(room.hostTokenHash, tokenHash(token)) {
		writeError(w, http.StatusForbidden, "host_only")
		return
	}
	delete(s.store.sessions, code)
	w.WriteHeader(http.StatusNoContent)
}

func main() {
	addr := ":8080"
	if value := strings.TrimSpace(os.Getenv("ADDR")); value != "" {
		addr = value
	}
	handler := newServer()
	httpServer := &http.Server{
		Addr: addr, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout: 60 * time.Second,
	}
	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		panic(err)
	}
}
