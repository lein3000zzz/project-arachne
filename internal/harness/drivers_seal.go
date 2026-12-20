package harness

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"
)

// keySealer encrypts driver API keys with AES-256-GCM bound to the row owner's
// ID so a ciphertext copied to another user's row cannot be opened.
type keySealer struct {
	aead cipher.AEAD
}

func newKeySealer(key []byte) (*keySealer, error) {
	if len(key) == 0 {
		return nil, nil
	}

	if len(key) != 32 {
		return nil, fmt.Errorf("%w: the key is %d bytes, not 32", ErrSealUnavailable, len(key))
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	return &keySealer{aead: aead}, nil
}

func (s *keySealer) seal(plain, ownerID string) ([]byte, error) {
	if s == nil {
		return nil, ErrSealUnavailable
	}

	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}

	return s.aead.Seal(nonce, nonce, []byte(plain), driverKeyAAD(ownerID)), nil
}

func (s *keySealer) open(sealed []byte, ownerID string) (string, error) {
	if s == nil {
		return "", ErrSealUnavailable
	}

	n := s.aead.NonceSize()
	if len(sealed) < n {
		return "", ErrKeyUnopenable
	}

	plain, err := s.aead.Open(nil, sealed[:n], sealed[n:], driverKeyAAD(ownerID))
	if err != nil {
		return "", ErrKeyUnopenable
	}

	return string(plain), nil
}

func driverKeyAAD(ownerID string) []byte {
	return []byte("arachne harness driver key, owner " + ownerID)
}

func keyHint(key string) string {
	r := []rune(key)
	if len(r) < 12 {
		return ""
	}

	return "…" + string(r[len(r)-4:])
}

// guardedTransport enforces the same SSRF rules as internal/endpoints: only
// public addresses may be dialled unless AllowPrivate or AllowedHosts permits
// the host. Checking in net.Dialer.Control prevents DNS rebinding bypasses.
func guardedTransport(allowPrivate bool, allowedHosts []string) http.RoundTripper {
	plain := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	guarded := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}

			if a, err := netip.ParseAddr(host); err != nil || !isPublicAddr(a) {
				return fmt.Errorf("%w: %s is inside the server's network", ErrDriverInvalid, host)
			}

			return nil
		},
	}

	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			if allowPrivate || slices.Contains(allowedHosts, strings.ToLower(host)) {
				return plain.DialContext(ctx, network, addr)
			}

			return guarded.DialContext(ctx, network, addr)
		},
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        100,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
}

func isPublicAddr(a netip.Addr) bool {
	a = a.Unmap()

	return a.IsValid() &&
		a.IsGlobalUnicast() &&
		!a.IsPrivate() &&
		!a.IsLoopback() &&
		!a.IsLinkLocalUnicast() &&
		!sharedSpace.Contains(a) &&
		!thisNetwork.Contains(a)
}

var (
	sharedSpace = netip.MustParsePrefix("100.64.0.0/10")
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
)
