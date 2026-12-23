package httpauth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"

	"github.com/nwverse/persona/server/internal/db"
)

type webAuthnMemStore struct {
	mu       sync.Mutex
	hash     string
	sessions map[string]db.AdminSession
	creds    []db.AdminWebAuthnCredential
}

func newWebAuthnMemStore(hash string) *webAuthnMemStore {
	return &webAuthnMemStore{hash: hash, sessions: map[string]db.AdminSession{}}
}

func (s *webAuthnMemStore) AdminPasswordHash(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hash, nil
}
func (s *webAuthnMemStore) SetAdminPassword(_ context.Context, hash string, ifUnset bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ifUnset && s.hash != "" {
		return false, nil
	}
	s.hash = hash
	return true, nil
}
func (s *webAuthnMemStore) SetAdminPasswordSignOut(_ context.Context, hash, keep string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hash = hash
	for k := range s.sessions {
		if k != keep {
			delete(s.sessions, k)
		}
	}
	return nil
}
func (s *webAuthnMemStore) CreateAdminSession(_ context.Context, sess db.AdminSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sess.IDHash] = sess
	return nil
}
func (s *webAuthnMemStore) AdminSessionByHash(_ context.Context, hash string) (*db.AdminSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[hash]
	if !ok {
		return nil, nil
	}
	return &sess, nil
}
func (s *webAuthnMemStore) DeleteAdminSession(_ context.Context, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, hash)
	return nil
}
func (s *webAuthnMemStore) AdminWebAuthnCredentials(context.Context) ([]db.AdminWebAuthnCredential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.AdminWebAuthnCredential, len(s.creds))
	copy(out, s.creds)
	return out, nil
}
func (s *webAuthnMemStore) CountAdminWebAuthnCredentials(context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.creds), nil
}
func (s *webAuthnMemStore) CreateAdminWebAuthnCredential(_ context.Context, c db.AdminWebAuthnCredential) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.creds = append(s.creds, c)
	return nil
}
func (s *webAuthnMemStore) UpdateAdminWebAuthnCredentialUsage(_ context.Context, credID []byte, credJSON json.RawMessage, signCount uint32, cloneWarning, backupEligible, backupState bool, usedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.creds {
		if bytes.Equal(s.creds[i].CredentialID, credID) {
			s.creds[i].CredentialJSON = credJSON
			s.creds[i].SignCount = signCount
			s.creds[i].CloneWarning = cloneWarning
			s.creds[i].BackupEligible = backupEligible
			s.creds[i].BackupState = backupState
			t := usedAt
			s.creds[i].LastUsedAt = &t
		}
	}
	return nil
}
func (s *webAuthnMemStore) DeleteAdminWebAuthnCredential(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.creds {
		if s.creds[i].ID == id {
			s.creds = append(s.creds[:i], s.creds[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

// softAuthenticator implements a minimal software FIDO2 / WebAuthn ES256 authenticator for tests.
type softAuthenticator struct {
	key    *ecdsa.PrivateKey
	credID []byte
	aaguid [16]byte
}

func newSoftAuthenticator(t *testing.T) *softAuthenticator {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credID := make([]byte, 32)
	if _, err := rand.Read(credID); err != nil {
		t.Fatal(err)
	}
	return &softAuthenticator{key: key, credID: credID}
}

func (a *softAuthenticator) cosePublicKey(t *testing.T) []byte {
	t.Helper()
	x := make([]byte, 32)
	y := make([]byte, 32)
	a.key.X.FillBytes(x)
	a.key.Y.FillBytes(y)
	m := map[int]any{
		1:  2,  // kty: EC2
		3:  -7, // alg: ES256
		-1: 1,  // crv: P-256
		-2: x,
		-3: y,
	}
	b, err := cbor.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (a *softAuthenticator) makeAttestation(t *testing.T, rpID, origin, challengeB64 string, signCount uint32) json.RawMessage {
	t.Helper()
	clientData, err := json.Marshal(map[string]any{
		"type":      "webauthn.create",
		"challenge": challengeB64,
		"origin":    origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte(rpID))
	coseKey := a.cosePublicKey(t)
	var authData bytes.Buffer
	authData.Write(rpHash[:])
	// Flags: UP (0x01) | UV (0x04) | AT (0x40) = 0x45
	authData.WriteByte(0x45)
	_ = binary.Write(&authData, binary.BigEndian, signCount)
	authData.Write(a.aaguid[:])
	_ = binary.Write(&authData, binary.BigEndian, uint16(len(a.credID)))
	authData.Write(a.credID)
	authData.Write(coseKey)

	attObj, err := cbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData.Bytes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	idStr := b64(a.credID)
	payload, err := json.Marshal(map[string]any{
		"id":    idStr,
		"rawId": idStr,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64(clientData),
			"attestationObject": b64(attObj),
			"transports":        []string{"usb", "internal"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func (a *softAuthenticator) makeAssertion(t *testing.T, rpID, origin, challengeB64 string, signCount uint32, corruptSig bool) json.RawMessage {
	t.Helper()
	clientData, err := json.Marshal(map[string]any{
		"type":      "webauthn.get",
		"challenge": challengeB64,
		"origin":    origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte(rpID))
	var authData bytes.Buffer
	authData.Write(rpHash[:])
	// Flags: UP (0x01) | UV (0x04) = 0x05
	authData.WriteByte(0x05)
	_ = binary.Write(&authData, binary.BigEndian, signCount)

	cdHash := sha256.Sum256(clientData)
	signed := append(append([]byte{}, authData.Bytes()...), cdHash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	if corruptSig {
		sig[len(sig)-1] ^= 0xff
	}
	b64 := base64.RawURLEncoding.EncodeToString
	idStr := b64(a.credID)
	payload, err := json.Marshal(map[string]any{
		"id":    idStr,
		"rawId": idStr,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64(clientData),
			"authenticatorData": b64(authData.Bytes()),
			"signature":         b64(sig),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func newWebAuthnTestAdmin(t *testing.T) (*Admin, *webAuthnMemStore, *http.ServeMux, *http.ServeMux) {
	t.Helper()
	hash, err := HashAdminPassword("correct-horse-battery")
	if err != nil {
		t.Fatal(err)
	}
	store := newWebAuthnMemStore(hash)
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	admin := New(Deps{
		HubName:    func() string { return "Test Hub" },
		HubID:      func() string { return "hub-test-123" },
		Version:    func() string { return "0.24.0" },
		File:       func() AdminConfig { return AdminConfig{Access: AccessLAN, SessionHours: 12} },
		Security:   func() SecurityView { return SecurityView{AuthFailures: 5, AuthWindowSeconds: 60, AuthBlockSeconds: 60} },
		Scope:      func() AdminScope { return AdminScope{Access: AccessLAN} },
		Now:        func() time.Time { return now },
		RemoteIP:   func(*http.Request) netip.Addr { return netip.MustParseAddr("127.0.0.1") },
		AdminStore: func() (AdminStore, bool) { return store, true },
	})
	open, closed := http.NewServeMux(), http.NewServeMux()
	admin.RegisterAuthRoutes(open, closed)
	return admin, store, open, closed
}

func TestWebAuthnOriginPolicy(t *testing.T) {
	cases := []struct {
		name   string
		host   string
		tls    bool
		origin string
		wantOK bool
		wantRP string
	}{
		{"bare ipv4 http", "10.199.197.229:18660", false, "", false, ""},
		{"bare ipv4 https", "10.199.197.229:18662", true, "", false, ""},
		{"loopback ipv4", "127.0.0.1:18660", false, "", false, ""},
		{"loopback ipv6", "[::1]:18660", false, "", false, ""},
		{"http domain rejected", "hub.example.com:18660", false, "", false, ""},
		{"https domain ok", "hub.example.com:18662", true, "https://hub.example.com:18662", true, "hub.example.com"},
		{"https domain default port", "hub.example.com:443", true, "https://hub.example.com", true, "hub.example.com"},
		{"https origin mismatch", "hub.example.com:18662", true, "https://evil.example.com", false, ""},
		{"http localhost ok", "localhost:18660", false, "http://localhost:18660", true, "localhost"},
		{"http sub localhost ok", "hub.localhost:18660", false, "http://hub.localhost:18660", true, "hub.localhost"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/webauthn/login/begin", nil)
			req.Host = tc.host
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rp, _, ok := webAuthnOriginForRequest(req)
			if ok != tc.wantOK || rp != tc.wantRP {
				t.Fatalf("got (rp=%q, ok=%v), want (rp=%q, ok=%v)", rp, ok, tc.wantRP, tc.wantOK)
			}
		})
	}
}

func TestAdminWebAuthnEndToEnd(t *testing.T) {
	_, _, open, closed := newWebAuthnTestAdmin(t)
	auth := newSoftAuthenticator(t)
	const host = "hub.example.com:18662"
	const origin = "https://hub.example.com:18662"
	const rpID = "hub.example.com"

	doReq := func(mux *http.ServeMux, method, path string, body any, useTLS bool, customHost string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		if customHost != "" {
			req.Host = customHost
		} else {
			req.Host = host
		}
		if useTLS {
			req.TLS = &tls.ConnectionState{}
			req.Header.Set("Origin", "https://"+req.Host)
		}
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Bare IP origin is refused cleanly.
	rec := doReq(closed, http.MethodPost, "/api/v1/admin/webauthn/register/begin", map[string]any{"name": "YubiKey"}, true, "10.199.197.229:18662")
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("webauthn_unsupported_origin")) {
		t.Fatalf("bare IP register/begin: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Register begin on HTTPS domain succeeds.
	rec = doReq(closed, http.MethodPost, "/api/v1/admin/webauthn/register/begin", map[string]any{"name": "YubiKey 5C"}, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("register/begin: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var regBegin struct {
		CeremonyID string `json:"ceremony_id"`
		Options    struct {
			PublicKey struct {
				Challenge string `json:"challenge"`
			} `json:"publicKey"`
		} `json:"options"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &regBegin); err != nil {
		t.Fatal(err)
	}
	if regBegin.CeremonyID == "" || regBegin.Options.PublicKey.Challenge == "" {
		t.Fatalf("missing ceremony or challenge: %+v", regBegin)
	}

	// 3. Register finish with genuine ES256 attestation.
	att := auth.makeAttestation(t, rpID, origin, regBegin.Options.PublicKey.Challenge, 1)
	rec = doReq(closed, http.MethodPost, "/api/v1/admin/webauthn/register/finish", map[string]any{
		"ceremony_id": regBegin.CeremonyID,
		"credential":  att,
	}, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("register/finish: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created WebAuthnCredentialView
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Name != "YubiKey 5C" {
		t.Fatalf("unexpected created cred: %+v", created)
	}

	// 4. Replaying the same registration ceremony fails.
	rec = doReq(closed, http.MethodPost, "/api/v1/admin/webauthn/register/finish", map[string]any{
		"ceremony_id": regBegin.CeremonyID,
		"credential":  att,
	}, true, "")
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("webauthn_bad_ceremony")) {
		t.Fatalf("replay register/finish: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 5. GET /state reports webauthn_supported=true and webauthn_count=1.
	rec = doReq(open, http.MethodGet, "/api/v1/admin/state", nil, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("state: %d %s", rec.Code, rec.Body.String())
	}
	var st StateView
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.WebAuthnSupported || st.WebAuthnCount != 1 {
		t.Fatalf("unexpected state: %+v", st)
	}

	// 6. Login begin + finish with genuine ES256 assertion (sign_count=2) issues admin session cookie + CSRF.
	rec = doReq(open, http.MethodPost, "/api/v1/admin/webauthn/login/begin", map[string]any{}, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login/begin: %d %s", rec.Code, rec.Body.String())
	}
	var loginBegin struct {
		CeremonyID string `json:"ceremony_id"`
		Options    struct {
			PublicKey struct {
				Challenge string `json:"challenge"`
			} `json:"publicKey"`
		} `json:"options"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &loginBegin); err != nil {
		t.Fatal(err)
	}
	assertion := auth.makeAssertion(t, rpID, origin, loginBegin.Options.PublicKey.Challenge, 2, false)
	rec = doReq(open, http.MethodPost, "/api/v1/admin/webauthn/login/finish", map[string]any{
		"ceremony_id": loginBegin.CeremonyID,
		"credential":  assertion,
	}, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login/finish: %d %s", rec.Code, rec.Body.String())
	}
	var loggedIn StateView
	if err := json.Unmarshal(rec.Body.Bytes(), &loggedIn); err != nil {
		t.Fatal(err)
	}
	if !loggedIn.LoggedIn || loggedIn.CSRF == "" || len(rec.Result().Cookies()) == 0 {
		t.Fatalf("expected signed-in state + cookie: state=%+v cookies=%v", loggedIn, rec.Result().Cookies())
	}

	// 7. Replaying the same login ceremony is rejected.
	rec = doReq(open, http.MethodPost, "/api/v1/admin/webauthn/login/finish", map[string]any{
		"ceremony_id": loginBegin.CeremonyID,
		"credential":  assertion,
	}, true, "")
	if rec.Code != http.StatusUnauthorized || !bytes.Contains(rec.Body.Bytes(), []byte("webauthn_bad_ceremony")) {
		t.Fatalf("replay login/finish: %d %s", rec.Code, rec.Body.String())
	}

	// 8. Clone warning: sign_count stays at 2 (<= stored 2) -> rejected with webauthn_cloned.
	rec = doReq(open, http.MethodPost, "/api/v1/admin/webauthn/login/begin", map[string]any{}, true, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &loginBegin)
	cloned := auth.makeAssertion(t, rpID, origin, loginBegin.Options.PublicKey.Challenge, 2, false)
	rec = doReq(open, http.MethodPost, "/api/v1/admin/webauthn/login/finish", map[string]any{
		"ceremony_id": loginBegin.CeremonyID,
		"credential":  cloned,
	}, true, "")
	if rec.Code != http.StatusUnauthorized || !bytes.Contains(rec.Body.Bytes(), []byte("webauthn_cloned")) {
		t.Fatalf("cloned login/finish: %d %s", rec.Code, rec.Body.String())
	}

	// 9. Bad signature rejected with webauthn_failed.
	rec = doReq(open, http.MethodPost, "/api/v1/admin/webauthn/login/begin", map[string]any{}, true, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &loginBegin)
	badSig := auth.makeAssertion(t, rpID, origin, loginBegin.Options.PublicKey.Challenge, 3, true)
	rec = doReq(open, http.MethodPost, "/api/v1/admin/webauthn/login/finish", map[string]any{
		"ceremony_id": loginBegin.CeremonyID,
		"credential":  badSig,
	}, true, "")
	if rec.Code != http.StatusUnauthorized || !bytes.Contains(rec.Body.Bytes(), []byte("webauthn_failed")) {
		t.Fatalf("bad sig login/finish: %d %s", rec.Code, rec.Body.String())
	}

	// 10. Delete credential & verify state count drops back to 0.
	rec = doReq(closed, http.MethodDelete, "/api/v1/admin/webauthn/credentials/"+created.ID, nil, true, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete credential: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(closed, http.MethodDelete, "/api/v1/admin/webauthn/credentials/"+created.ID, nil, true, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing credential: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(open, http.MethodGet, "/api/v1/admin/state", nil, true, "")
	var afterDel StateView
	_ = json.Unmarshal(rec.Body.Bytes(), &afterDel)
	if afterDel.WebAuthnCount != 0 {
		t.Fatalf("expected webauthn_count=0 after delete, got %d", afterDel.WebAuthnCount)
	}
}
