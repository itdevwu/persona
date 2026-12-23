package db

import (
	"context"
	"encoding/json"
	"time"
)

// AdminWebAuthnCredential is a FIDO2 / WebAuthn credential registered for the hub admin console.
type AdminWebAuthnCredential struct {
	ID             string
	CredentialID   []byte
	Name           string
	CredentialJSON json.RawMessage
	SignCount      uint32
	CloneWarning   bool
	Transports     []string
	BackupEligible bool
	BackupState    bool
	CreatedAt      time.Time
	LastUsedAt     *time.Time
}

// AdminWebAuthnCredentials returns all registered admin WebAuthn credentials, newest first.
func (d *DB) AdminWebAuthnCredentials(ctx context.Context) ([]AdminWebAuthnCredential, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT id, credential_id, name, credential_json, sign_count, clone_warning, transports,
		       backup_eligible, backup_state, created_at, last_used_at
		FROM admin_webauthn_credentials
		ORDER BY created_at DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminWebAuthnCredential
	for rows.Next() {
		var c AdminWebAuthnCredential
		var signCount int64
		if err := rows.Scan(
			&c.ID, &c.CredentialID, &c.Name, &c.CredentialJSON, &signCount, &c.CloneWarning,
			&c.Transports, &c.BackupEligible, &c.BackupState, &c.CreatedAt, &c.LastUsedAt,
		); err != nil {
			return nil, err
		}
		if signCount >= 0 {
			c.SignCount = uint32(signCount)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountAdminWebAuthnCredentials returns how many admin WebAuthn credentials are registered.
func (d *DB) CountAdminWebAuthnCredentials(ctx context.Context) (int, error) {
	var n int
	err := d.pool.QueryRow(ctx, `SELECT count(*) FROM admin_webauthn_credentials`).Scan(&n)
	return n, err
}

// CreateAdminWebAuthnCredential inserts a new admin WebAuthn credential.
func (d *DB) CreateAdminWebAuthnCredential(ctx context.Context, c AdminWebAuthnCredential) error {
	transports := c.Transports
	if transports == nil {
		transports = []string{}
	}
	_, err := d.pool.Exec(ctx, `
		INSERT INTO admin_webauthn_credentials
			(id, credential_id, name, credential_json, sign_count, clone_warning, transports, backup_eligible, backup_state, created_at, last_used_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		c.ID, c.CredentialID, c.Name, c.CredentialJSON, int64(c.SignCount), c.CloneWarning,
		transports, c.BackupEligible, c.BackupState, c.CreatedAt, c.LastUsedAt,
	)
	return err
}

// UpdateAdminWebAuthnCredentialUsage persists updated authenticator state and last_used_at after a successful login.
func (d *DB) UpdateAdminWebAuthnCredentialUsage(ctx context.Context, credentialID []byte, credentialJSON json.RawMessage, signCount uint32, cloneWarning, backupEligible, backupState bool, usedAt time.Time) error {
	_, err := d.pool.Exec(ctx, `
		UPDATE admin_webauthn_credentials
		SET credential_json = $2,
		    sign_count = $3,
		    clone_warning = $4,
		    backup_eligible = $5,
		    backup_state = $6,
		    last_used_at = $7
		WHERE credential_id = $1`,
		credentialID, credentialJSON, int64(signCount), cloneWarning, backupEligible, backupState, usedAt,
	)
	return err
}

// DeleteAdminWebAuthnCredential deletes one credential by its row ID.
func (d *DB) DeleteAdminWebAuthnCredential(ctx context.Context, id string) (bool, error) {
	tag, err := d.pool.Exec(ctx, `DELETE FROM admin_webauthn_credentials WHERE id = $1`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ClearAdminWebAuthnCredentials deletes all registered admin WebAuthn credentials.
func (d *DB) ClearAdminWebAuthnCredentials(ctx context.Context) error {
	_, err := d.pool.Exec(ctx, `DELETE FROM admin_webauthn_credentials`)
	return err
}
