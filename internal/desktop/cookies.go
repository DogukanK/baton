package desktop

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"github.com/DogukanK/baton/internal/keychain"
	_ "modernc.org/sqlite"
)

// ReadCookies returns the claude.ai cookies in dir/Cookies (a snapshot or Desktop's own dir), decrypted.
// Values are secrets: callers must never log or print them.
func ReadCookies(dir string, kc keychain.Keychain) (map[string]string, error) {
	pw, err := kc.Get("Claude Safe Storage", "Claude")
	if err != nil {
		return nil, fmt.Errorf("cookie key: %w", err)
	}
	key, err := pbkdf2.Key(sha1.New, string(pw), []byte("saltysalt"), 1003, 16)
	if err != nil {
		return nil, err
	}
	db, err := openCookies(dir)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	version, err := cookieVersion(db)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`select host_key, name, value, encrypted_value from cookies where host_key in ('claude.ai', '.claude.ai')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jar := map[string]string{}
	for rows.Next() {
		var host, name, plain string
		var enc []byte
		if err := rows.Scan(&host, &name, &plain, &enc); err != nil {
			return nil, err
		}
		if len(enc) == 0 {
			jar[name] = plain
			continue
		}
		v, err := decryptCookie(key, enc, host, version)
		if err != nil {
			return nil, fmt.Errorf("cookie %s: %w", name, err)
		}
		jar[name] = v
	}
	return jar, rows.Err()
}

// decryptCookie undoes Chromium's macOS v10 scheme: AES-128-CBC, IV of 16 spaces, PKCS7,
// and from db version 24 a SHA-256 of the host prepended to the plaintext.
func decryptCookie(key, enc []byte, host string, version int) (string, error) {
	ct, ok := bytes.CutPrefix(enc, []byte("v10"))
	if !ok || len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return "", errors.New("unsupported encryption format")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	out := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, bytes.Repeat([]byte(" "), aes.BlockSize)).CryptBlocks(out, ct)
	pad := int(out[len(out)-1])
	if pad < 1 || pad > aes.BlockSize || !bytes.Equal(out[len(out)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return "", errors.New("bad padding (wrong key?)")
	}
	out = out[:len(out)-pad]
	if version >= 24 {
		h := sha256.Sum256([]byte(host))
		if len(out) < len(h) || !bytes.Equal(out[:len(h)], h[:]) {
			return "", errors.New("host hash mismatch (wrong key?)")
		}
		out = out[len(h):]
	}
	return string(out), nil
}

// openCookies opens dir/Cookies with immutable=1: no locks, no journal, no writes, so reading can never
// disturb Desktop or a snapshot.
func openCookies(dir string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "Cookies"), RawQuery: "mode=ro&immutable=1"}
	return sql.Open("sqlite", u.String())
}

func cookieVersion(db *sql.DB) (int, error) {
	var v int
	if err := db.QueryRow(`select value from meta where key = 'version'`).Scan(&v); err != nil {
		return 0, fmt.Errorf("cookie db version: %w", err)
	}
	return v, nil
}

// SessionExpires is when the claude.ai sign-in in dir ends, zero when its cookie doesn't say. claude.ai gives it four more
// weeks whenever it is used.
func SessionExpires(dir string) time.Time {
	db, err := openCookies(dir)
	if err != nil {
		return time.Time{}
	}
	defer db.Close()
	const y1601 = -11644473600 * 1000000 // where Chromium's time starts, on Unix's
	var at int64                         // microseconds; 0 for one that lasts until Desktop quits
	err = db.QueryRow(`select expires_utc from cookies where host_key in ('claude.ai', '.claude.ai') and name = 'sessionKey'`).Scan(&at)
	if err != nil || at == 0 {
		return time.Time{}
	}
	return time.UnixMicro(y1601 + at)
}

// CookieVersion is the meta version of dir/Cookies; the decryption scheme depends on it.
func CookieVersion(dir string) (int, error) {
	db, err := openCookies(dir)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	return cookieVersion(db)
}
