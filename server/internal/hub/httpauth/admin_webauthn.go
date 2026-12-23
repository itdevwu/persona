package httpauth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/nwverse/persona/server/internal/db"
)

// AdminWebAuthnStore persists FIDO2 / WebAuthn credentials for the hub admin console.
// Kept as a focused optional interface satisfied by *db.DB so unrelated test doubles of AdminStore need not implement it.
type AdminWebAuthnStore interface {
	AdminWebAuthnCredentials(ctx context.Context) ([]db.AdminWebAuthnCredential, error)
	CountAdminWebAuthnCredentials(ctx context.Context) (int, error)
	CreateAdminWebAuthnCredential(ctx context.Context, c db.AdminWebAuthnCredential) error
	UpdateAdminWebAuthnCredentialUsage(ctx context.Context, credentialID []byte, credentialJSON json.RawMessage, signCount uint32, cloneWarning, backupEligible, backupState bool, usedAt time.Time) error
	DeleteAdminWebAuthnCredential(ctx context.Context, id string) (bool, error)
}

const (
	webAuthnCeremonyTTL   = 5 * time.Minute
	webAuthnCeremonyLimit = 64
	webAuthnNameMaxRunes  = 80
)

const (
	webAuthnCeremonyRegister = "register"
	webAuthnCeremonyLogin    = "login"
)

type webAuthnCeremony struct {
	kind      string
	session   *webauthn.SessionData
	rpID      string
	origin    string
	name      string
	createdAt time.Time
	expiresAt time.Time
}

type webAuthnCeremonyBook struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]webAuthnCeremony
}

func newWebAuthnCeremonyBook(now func() time.Time) *webAuthnCeremonyBook {
	if now == nil {
		now = time.Now
	}
	return &webAuthnCeremonyBook{now: now, entries: map[string]webAuthnCeremony{}}
}

func (b *webAuthnCeremonyBook) Put(c webAuthnCeremony) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for id, e := range b.entries {
		if !now.Before(e.expiresAt) {
			delete(b.entries, id)
		}
	}
	for len(b.entries) >= webAuthnCeremonyLimit {
		var oldestID string
		var oldestAt time.Time
		for id, e := range b.entries {
			if oldestID == "" || e.createdAt.Before(oldestAt) {
				oldestID = id
				oldestAt = e.createdAt
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.entries, oldestID)
	}
	c.createdAt = now
	c.expiresAt = now.Add(webAuthnCeremonyTTL)
	id := RandomToken()
	b.entries[id] = c
	return id
}

// Take atomically removes and returns the ceremony when it exists, matches kind and has not expired.
// Single-use removal before cryptographic verification prevents challenge replay.
func (b *webAuthnCeremonyBook) Take(id, kind string) (webAuthnCeremony, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.entries[id]
	if !ok {
		return webAuthnCeremony{}, false
	}
	delete(b.entries, id)
	if c.kind != kind || !b.now().Before(c.expiresAt) {
		return webAuthnCeremony{}, false
	}
	return c, true
}

// webAuthnOriginForRequest derives the WebAuthn Relying Party ID and canonical origin from the request.
// W3C WebAuthn requires a valid domain name (never a bare IP address) over HTTPS, or localhost / *.localhost.
func webAuthnOriginForRequest(r *http.Request) (rpID, origin string, ok bool) {
	rawHost := strings.TrimSpace(r.Host)
	if rawHost == "" {
		return "", "", false
	}
	host := rawHost
	port := ""
	if h, p, err := net.SplitHostPort(rawHost); err == nil {
		host, port = h, p
	} else if strings.HasPrefix(rawHost, "[") && strings.HasSuffix(rawHost, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(rawHost, "["), "]")
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return "", "", false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return "", "", false
	}
	isLocalhost := host == "localhost" || strings.HasSuffix(host, ".localhost")
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if !isLocalhost {
		return "", "", false
	}
	hostPort := host
	if port != "" && !((scheme == "https" && port == "443") || (scheme == "http" && port == "80")) {
		hostPort = net.JoinHostPort(host, port)
	}
	origin = scheme + "://" + hostPort
	if hdr := strings.TrimSpace(r.Header.Get("Origin")); hdr != "" {
		if !strings.EqualFold(hdr, origin) {
			return "", "", false
		}
	}
	return host, origin, true
}

type adminWebAuthnUser struct {
	id          []byte
	displayName string
	creds       []webauthn.Credential
}

func (u adminWebAuthnUser) WebAuthnID() []byte                         { return u.id }
func (u adminWebAuthnUser) WebAuthnName() string                       { return "admin" }
func (u adminWebAuthnUser) WebAuthnDisplayName() string                { return u.displayName }
func (u adminWebAuthnUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (a *Admin) webAuthnDB() (AdminWebAuthnStore, bool) {
	store, ok := a.adminDB()
	if !ok {
		return nil, false
	}
	ws, ok := store.(AdminWebAuthnStore)
	return ws, ok
}

func (a *Admin) newWebAuthn(rpID, origin string) (*webauthn.WebAuthn, error) {
	name := "Persona Admin"
	if a.d.HubName != nil {
		if hn := strings.TrimSpace(a.d.HubName()); hn != "" {
			name = hn
		}
	}
	return webauthn.New(&webauthn.Config{
		RPDisplayName: name,
		RPID:          rpID,
		RPOrigins:     []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			UserVerification: protocol.VerificationPreferred,
		},
		AttestationPreference: protocol.PreferNoAttestation,
	})
}

func (a *Admin) webAuthnUser(ctx context.Context, ws AdminWebAuthnStore) (adminWebAuthnUser, []db.AdminWebAuthnCredential, error) {
	rows, err := ws.AdminWebAuthnCredentials(ctx)
	if err != nil {
		return adminWebAuthnUser{}, nil, err
	}
	creds := make([]webauthn.Credential, 0, len(rows))
	for _, row := range rows {
		var c webauthn.Credential
		if err := json.Unmarshal(row.CredentialJSON, &c); err != nil {
			continue
		}
		if len(c.ID) == 0 {
			c.ID = row.CredentialID
		}
		c.Authenticator.SignCount = row.SignCount
		c.Authenticator.CloneWarning = row.CloneWarning
		c.Flags.BackupEligible = row.BackupEligible
		c.Flags.BackupState = row.BackupState
		creds = append(creds, c)
	}
	hubID := "persona-hub"
	if a.d.HubID != nil {
		if id := strings.TrimSpace(a.d.HubID()); id != "" {
			hubID = id
		}
	}
	sum := sha256.Sum256([]byte("persona-admin-webauthn:" + hubID))
	displayName := "Persona Admin"
	if a.d.HubName != nil {
		if hn := strings.TrimSpace(a.d.HubName()); hn != "" {
			displayName = hn + " Admin"
		}
	}
	return adminWebAuthnUser{id: sum[:], displayName: displayName, creds: creds}, rows, nil
}

func toWebAuthnCredentialView(c db.AdminWebAuthnCredential) WebAuthnCredentialView {
	transports := c.Transports
	if transports == nil {
		transports = []string{}
	}
	return WebAuthnCredentialView{
		ID:             c.ID,
		Name:           c.Name,
		Transports:     transports,
		BackupEligible: c.BackupEligible,
		BackupState:    c.BackupState,
		CloneWarning:   c.CloneWarning,
		CreatedAt:      c.CreatedAt,
		LastUsedAt:     c.LastUsedAt,
	}
}

func sanitizeWebAuthnName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "Security key", nil
	}
	if utf8.RuneCountInString(name) > webAuthnNameMaxRunes {
		return "", fmt.Errorf("security key name must be at most %d characters", webAuthnNameMaxRunes)
	}
	return name, nil
}

// HandleWebAuthnCredentials is GET /api/v1/admin/webauthn/credentials.
func (a *Admin) HandleWebAuthnCredentials(w http.ResponseWriter, r *http.Request) {
	ws, ok := a.webAuthnDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	rows, err := ws.AdminWebAuthnCredentials(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	rpID, _, supported := webAuthnOriginForRequest(r)
	out := make([]WebAuthnCredentialView, 0, len(rows))
	for _, row := range rows {
		out = append(out, toWebAuthnCredentialView(row))
	}
	resp := WebAuthnCredentialsResponse{
		Supported:   supported,
		RPID:        rpID,
		Credentials: out,
	}
	if !supported {
		resp.UnsupportedReason = "https_domain_required"
	}
	writeJSON(w, resp)
}

// HandleWebAuthnRegisterBegin is POST /api/v1/admin/webauthn/register/begin.
func (a *Admin) HandleWebAuthnRegisterBegin(w http.ResponseWriter, r *http.Request) {
	ws, ok := a.webAuthnDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	rpID, origin, supported := webAuthnOriginForRequest(r)
	if !supported {
		writeErrCode(w, http.StatusBadRequest, "webauthn_unsupported_origin",
			errors.New("WebAuthn requires HTTPS with a domain name (or localhost), not a bare IP address"))
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	name, err := sanitizeWebAuthnName(in.Name)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_name", err)
		return
	}
	user, _, err := a.webAuthnUser(r.Context(), ws)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	wa, err := a.newWebAuthn(rpID, origin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	exclusions := make([]protocol.CredentialDescriptor, 0, len(user.creds))
	for _, c := range user.creds {
		exclusions = append(exclusions, c.Descriptor())
	}
	creation, session, err := wa.BeginRegistration(user, webauthn.WithExclusions(exclusions))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	ceremonyID := a.webauthn.Put(webAuthnCeremony{
		kind:    webAuthnCeremonyRegister,
		session: session,
		rpID:    rpID,
		origin:  origin,
		name:    name,
	})
	writeJSON(w, webAuthnBeginResponse{
		CeremonyID: ceremonyID,
		Options:    creation,
	})
}

// HandleWebAuthnRegisterFinish is POST /api/v1/admin/webauthn/register/finish.
func (a *Admin) HandleWebAuthnRegisterFinish(w http.ResponseWriter, r *http.Request) {
	ws, ok := a.webAuthnDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	rpID, origin, supported := webAuthnOriginForRequest(r)
	if !supported {
		writeErrCode(w, http.StatusBadRequest, "webauthn_unsupported_origin",
			errors.New("WebAuthn requires HTTPS with a domain name (or localhost), not a bare IP address"))
		return
	}
	var in struct {
		CeremonyID string          `json:"ceremony_id"`
		Credential json.RawMessage `json:"credential"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	ceremony, ok := a.webauthn.Take(strings.TrimSpace(in.CeremonyID), webAuthnCeremonyRegister)
	if !ok || ceremony.rpID != rpID || ceremony.origin != origin {
		writeErrCode(w, http.StatusBadRequest, "webauthn_bad_ceremony",
			errors.New("registration challenge is missing, expired, or already used"))
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Credential)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "webauthn_failed", fmt.Errorf("invalid security key response: %w", err))
		return
	}
	user, _, err := a.webAuthnUser(r.Context(), ws)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	wa, err := a.newWebAuthn(rpID, origin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	cred, err := wa.CreateCredential(user, *ceremony.session, parsed)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "webauthn_failed", fmt.Errorf("security key verification failed: %w", err))
		return
	}
	rawCred, err := json.Marshal(cred)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	transports := make([]string, 0, len(cred.Transport))
	for _, tr := range cred.Transport {
		if s := string(tr); s != "" {
			transports = append(transports, s)
		}
	}
	row := db.AdminWebAuthnCredential{
		ID:             RandomToken(),
		CredentialID:   cred.ID,
		Name:           ceremony.name,
		CredentialJSON: rawCred,
		SignCount:      cred.Authenticator.SignCount,
		CloneWarning:   cred.Authenticator.CloneWarning,
		Transports:     transports,
		BackupEligible: cred.Flags.BackupEligible,
		BackupState:    cred.Flags.BackupState,
		CreatedAt:      a.now().UTC(),
	}
	if err := ws.CreateAdminWebAuthnCredential(r.Context(), row); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	a.logf("admin: WebAuthn security key %q registered (source %s)", row.Name, MaskedSourceAddr(a.remoteIP(r)))
	writeJSON(w, toWebAuthnCredentialView(row))
}

// HandleWebAuthnDeleteCredential is DELETE /api/v1/admin/webauthn/credentials/{id}.
func (a *Admin) HandleWebAuthnDeleteCredential(w http.ResponseWriter, r *http.Request) {
	ws, ok := a.webAuthnDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrCode(w, http.StatusBadRequest, "invalid_id", errors.New("missing credential id"))
		return
	}
	deleted, err := ws.DeleteAdminWebAuthnCredential(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !deleted {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("security key not found"))
		return
	}
	a.logf("admin: WebAuthn security key %s removed (source %s)", id, MaskedSourceAddr(a.remoteIP(r)))
	writeJSON(w, webAuthnOKResponse{OK: true})
}

// HandleWebAuthnLoginBegin is POST /api/v1/admin/webauthn/login/begin.
func (a *Admin) HandleWebAuthnLoginBegin(w http.ResponseWriter, r *http.Request) {
	store, ok := a.adminDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	ws, ok := a.webAuthnDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	if a.rateLimited(w, r) {
		return
	}
	hash, err := store.AdminPasswordHash(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if hash == "" {
		writeErrCode(w, http.StatusConflict, "not_set", errors.New("no administrator password yet: set one first"))
		return
	}
	rpID, origin, supported := webAuthnOriginForRequest(r)
	if !supported {
		writeErrCode(w, http.StatusBadRequest, "webauthn_unsupported_origin",
			errors.New("WebAuthn requires HTTPS with a domain name (or localhost), not a bare IP address"))
		return
	}
	user, _, err := a.webAuthnUser(r.Context(), ws)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if len(user.creds) == 0 {
		writeErrCode(w, http.StatusNotFound, "webauthn_no_credentials", errors.New("no security keys registered"))
		return
	}
	wa, err := a.newWebAuthn(rpID, origin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	assertion, session, err := wa.BeginLogin(user)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	ceremonyID := a.webauthn.Put(webAuthnCeremony{
		kind:    webAuthnCeremonyLogin,
		session: session,
		rpID:    rpID,
		origin:  origin,
	})
	writeJSON(w, webAuthnBeginResponse{
		CeremonyID: ceremonyID,
		Options:    assertion,
	})
}

// HandleWebAuthnLoginFinish is POST /api/v1/admin/webauthn/login/finish.
func (a *Admin) HandleWebAuthnLoginFinish(w http.ResponseWriter, r *http.Request) {
	store, ok := a.adminDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	ws, ok := a.webAuthnDB()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	if a.rateLimited(w, r) {
		return
	}
	hash, err := store.AdminPasswordHash(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if hash == "" {
		writeErrCode(w, http.StatusConflict, "not_set", errors.New("no administrator password yet: set one first"))
		return
	}
	rpID, origin, supported := webAuthnOriginForRequest(r)
	if !supported {
		writeErrCode(w, http.StatusBadRequest, "webauthn_unsupported_origin",
			errors.New("WebAuthn requires HTTPS with a domain name (or localhost), not a bare IP address"))
		return
	}
	var in struct {
		CeremonyID string          `json:"ceremony_id"`
		Credential json.RawMessage `json:"credential"`
	}
	if !ReadAdminJSON(w, r, &in) {
		return
	}
	ceremony, ok := a.webauthn.Take(strings.TrimSpace(in.CeremonyID), webAuthnCeremonyLogin)
	if !ok || ceremony.rpID != rpID || ceremony.origin != origin {
		a.failed(r)
		writeErrCode(w, http.StatusUnauthorized, "webauthn_bad_ceremony",
			errors.New("sign-in challenge is missing, expired, or already used"))
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(in.Credential)
	if err != nil {
		a.failed(r)
		writeErrCode(w, http.StatusUnauthorized, "webauthn_failed", errors.New("security key verification failed"))
		return
	}
	user, _, err := a.webAuthnUser(r.Context(), ws)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	wa, err := a.newWebAuthn(rpID, origin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	cred, err := wa.ValidateLogin(user, *ceremony.session, parsed)
	if err != nil {
		a.failed(r)
		a.logf("admin: WebAuthn sign-in failed from %s: %v", MaskedSourceAddr(a.remoteIP(r)), err)
		writeErrCode(w, http.StatusUnauthorized, "webauthn_failed", errors.New("security key verification failed"))
		return
	}
	rawCred, err := json.Marshal(cred)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if cred.Authenticator.CloneWarning {
		_ = ws.UpdateAdminWebAuthnCredentialUsage(r.Context(), cred.ID, rawCred, cred.Authenticator.SignCount, true, cred.Flags.BackupEligible, cred.Flags.BackupState, a.now().UTC())
		a.failed(r)
		a.logf("admin: WebAuthn cloned-authenticator warning rejected from %s", MaskedSourceAddr(a.remoteIP(r)))
		writeErrCode(w, http.StatusUnauthorized, "webauthn_cloned", errors.New("security key sign counter did not advance; sign in with your password and replace the key"))
		return
	}
	if err := ws.UpdateAdminWebAuthnCredentialUsage(r.Context(), cred.ID, rawCred, cred.Authenticator.SignCount, false, cred.Flags.BackupEligible, cred.Flags.BackupState, a.now().UTC()); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	a.signedIn(w, r, store)
}

type webAuthnBeginResponse struct {
	CeremonyID string `json:"ceremony_id"`
	Options    any    `json:"options"`
}

type webAuthnOKResponse struct {
	OK bool `json:"ok"`
}
