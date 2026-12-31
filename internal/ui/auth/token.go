package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// TokenPath starts every path that acts as the user. In Kuratio Workloads all of
// the API does.
const TokenPath = "/api/v1/me/"

// The user's ID token is a login to the Kubernetes API, so it is kept apart
// from the session: encrypted, never sent to another site, and only sent back
// for the paths that use it. A browser takes about 4 KB per cookie, and a token
// with many groups is larger, so it is split.
const (
	tokenCookie    = "kur8io_ui_token"
	tokenChunk     = 3500
	maxTokenChunks = 5
)

// ErrSignIn means that there is no valid token: the user must sign in again.
var ErrSignIn = errors.New("sign in again: the login for changes has ended")

type storedToken struct {
	Token   string `json:"t"`
	Expires int64  `json:"exp"`
}

func (a *Auth) aead() (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, a.key, nil, "kur8io-ui token cookie", 32)
	if err != nil {
		return nil, fmt.Errorf("deriving key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("creating cipher: %w", err)
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// setToken stores the token for this subject until it expires.
func (a *Auth) setToken(w http.ResponseWriter, subject, token string, expires time.Time) error {
	a.clearToken(w)
	gcm, err := a.aead()
	if err != nil {
		return err
	}
	data, err := json.Marshal(storedToken{Token: token, Expires: expires.Unix()})
	if err != nil {
		return fmt.Errorf("encoding token: %w", err)
	}
	s := base64.RawURLEncoding.EncodeToString(gcm.Seal(nil, nil, data, []byte(subject)))
	n := (len(s) + tokenChunk - 1) / tokenChunk
	if n > maxTokenChunks {
		return fmt.Errorf("the ID token is too large for cookies (%d bytes)", len(token))
	}
	for i := range n {
		v := s[i*tokenChunk : min((i+1)*tokenChunk, len(s))]
		if i == 0 {
			v = strconv.Itoa(n) + "." + v
		}
		http.SetCookie(w, a.tokenCookie(i, v, int(time.Until(expires).Seconds())))
	}
	return nil
}

func (a *Auth) tokenCookie(i int, value string, maxAge int) *http.Cookie {
	path := TokenPath
	if a.cfg.TokenForAll {
		path = "/api/"
	}
	return &http.Cookie{
		Name: tokenCookie + strconv.Itoa(i), Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode,
	}
}

func (a *Auth) clearToken(w http.ResponseWriter) {
	for i := range maxTokenChunks {
		http.SetCookie(w, a.tokenCookie(i, "", -1))
	}
}

// Token returns the signed-in user's ID token, or ErrSignIn. It must belong to
// the same user as the session.
func (a *Auth) Token(r *http.Request) (string, error) {
	u, ok := a.session(r)
	if !ok {
		return "", ErrSignIn
	}
	var b strings.Builder
	n := 1
	for i := 0; i < n; i++ {
		c, err := r.Cookie(tokenCookie + strconv.Itoa(i))
		if err != nil {
			return "", ErrSignIn
		}
		v := c.Value
		if i == 0 {
			count, rest, _ := strings.Cut(v, ".")
			if n, err = strconv.Atoi(count); err != nil || n < 1 || n > maxTokenChunks {
				return "", ErrSignIn
			}
			v = rest
		}
		b.WriteString(v)
	}
	sealed, err := base64.RawURLEncoding.DecodeString(b.String())
	if err != nil {
		return "", ErrSignIn
	}
	gcm, err := a.aead()
	if err != nil {
		return "", err
	}
	data, err := gcm.Open(nil, nil, sealed, []byte(u.Subject))
	if err != nil {
		return "", ErrSignIn
	}
	var t storedToken
	if json.Unmarshal(data, &t) != nil || t.Token == "" || t.Expires <= time.Now().Unix() {
		return "", ErrSignIn
	}
	return t.Token, nil
}
