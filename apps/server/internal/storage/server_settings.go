package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ServerSetting reads one installation-wide setting.
func (database *Database) ServerSetting(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT value FROM server_settings WHERE key=?`), key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// ClaimServerSetting records an installation-wide setting only when it is not
// yet set, and reports whether this call recorded it. Concurrent claims
// record exactly one value.
func (database *Database) ClaimServerSetting(ctx context.Context, key, value string) (bool, error) {
	result, err := database.sql.ExecContext(ctx, database.bind(
		`INSERT INTO server_settings (key,value,updated_at) VALUES (?,?,?) ON CONFLICT (key) DO NOTHING`),
		key, value, formatTime(time.Now()))
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected == 1, err
}

// ServerNameMaxLength is the most characters a server name may have.
const ServerNameMaxLength = 64

const serverNameSetting = "server-name.v1"

// ErrServerNameInvalid reports a server name that is too long or holds a
// control character.
var ErrServerNameInvalid = errors.New("invalid server name")

// NormalizeServerName trims a server name and checks it: at most
// ServerNameMaxLength characters, valid UTF-8, and no control, bidirectional
// control or line-break characters. An empty result means no name.
func NormalizeServerName(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", ErrServerNameInvalid
	}
	name := strings.TrimSpace(raw)
	if utf8.RuneCountInString(name) > ServerNameMaxLength {
		return "", ErrServerNameInvalid
	}
	for _, character := range name {
		if unicode.IsControl(character) || unicode.In(character, unicode.Zl, unicode.Zp, unicode.Bidi_Control) {
			return "", ErrServerNameInvalid
		}
	}
	return name, nil
}

// ServerName reads the name an administrator gave the server; empty when
// none is set.
func (database *Database) ServerName(ctx context.Context) (string, error) {
	name, _, err := database.ServerSetting(ctx, serverNameSetting)
	if err != nil {
		return "", fmt.Errorf("read server name: %w", err)
	}
	return name, nil
}

// SetServerName saves a server name, normalized; an empty one removes it.
func (database *Database) SetServerName(ctx context.Context, raw string) (string, error) {
	name, err := NormalizeServerName(raw)
	if err != nil {
		return "", err
	}
	if name == "" {
		_, err = database.sql.ExecContext(ctx, database.bind(`DELETE FROM server_settings WHERE key=?`), serverNameSetting)
	} else {
		_, err = database.sql.ExecContext(ctx, database.bind(`INSERT INTO server_settings (key,value,updated_at) VALUES (?,?,?)
			ON CONFLICT (key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`),
			serverNameSetting, name, formatTime(time.Now()))
	}
	if err != nil {
		return "", fmt.Errorf("save server name: %w", err)
	}
	return name, nil
}
