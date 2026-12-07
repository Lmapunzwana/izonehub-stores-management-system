package security

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

var b64 = base64.RawURLEncoding

// Signer issues ES256 access tokens.
type Signer struct {
	Key *ecdsa.PrivateKey
	KID string
	Iss string
}

// NewSigner builds a signer from a PEM EC private key; with empty pem it generates an ephemeral key (dev only).
func NewSigner(pemKey, iss string) (*Signer, error) {
	var k *ecdsa.PrivateKey
	if strings.TrimSpace(pemKey) == "" {
		var err error
		if k, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return nil, err
		}
	} else {
		block, _ := pem.Decode([]byte(pemKey))
		if block == nil {
			return nil, errors.New("signing key: not PEM")
		}
		var err error
		if k, err = x509.ParseECPrivateKey(block.Bytes); err != nil {
			return nil, fmt.Errorf("signing key: %w", err)
		}
		if k.Curve != elliptic.P256() {
			return nil, errors.New("signing key must be P-256")
		}
	}
	return &Signer{Key: k, KID: thumbprint(&k.PublicKey), Iss: iss}, nil
}

func thumbprint(pub *ecdsa.PublicKey) string {
	h := sha256.Sum256(append(pub.X.Bytes(), pub.Y.Bytes()...))
	return b64.EncodeToString(h[:8])
}

func pad32(b *big.Int) []byte {
	out := make([]byte, 32)
	b.FillBytes(out)
	return out
}

// Sign returns a compact JWT.
func (s *Signer) Sign(c *Claims) (string, error) {
	c.Iss = s.Iss
	hdr, _ := json.Marshal(map[string]string{"alg": "ES256", "typ": "JWT", "kid": s.KID})
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	signing := b64.EncodeToString(hdr) + "." + b64.EncodeToString(body)
	digest := sha256.Sum256([]byte(signing))
	r, sg, err := ecdsa.Sign(rand.Reader, s.Key, digest[:])
	if err != nil {
		return "", err
	}
	return signing + "." + b64.EncodeToString(append(pad32(r), pad32(sg)...)), nil
}

// JWKS returns the public key set document.
func (s *Signer) JWKS() map[string]any {
	return map[string]any{"keys": []map[string]string{{
		"kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "kid": s.KID,
		"x": b64.EncodeToString(pad32(s.Key.X)), "y": b64.EncodeToString(pad32(s.Key.Y)),
	}}}
}

// Verifier validates access tokens.
type Verifier interface {
	Verify(token string) (*Claims, error)
}

var ErrInvalidToken = errors.New("invalid token")

func verifyWith(token string, lookup func(kid string) *ecdsa.PublicKey, iss string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, ErrInvalidToken
	}
	hb, err := b64.DecodeString(parts[0])
	if err != nil {
		return nil, ErrInvalidToken
	}
	var hdr struct{ Alg, Kid string }
	if json.Unmarshal(hb, &hdr) != nil || hdr.Alg != "ES256" {
		return nil, ErrInvalidToken
	}
	pub := lookup(hdr.Kid)
	if pub == nil {
		return nil, ErrInvalidToken
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, ErrInvalidToken
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return nil, ErrInvalidToken
	}
	cb, err := b64.DecodeString(parts[1])
	if err != nil {
		return nil, ErrInvalidToken
	}
	var c Claims
	if json.Unmarshal(cb, &c) != nil {
		return nil, ErrInvalidToken
	}
	now := time.Now().Unix()
	if c.Exp == 0 || now > c.Exp+30 || c.Iat > now+60 || (iss != "" && c.Iss != iss) {
		return nil, ErrInvalidToken
	}
	return &c, nil
}

// LocalVerifier verifies against one in-process key (used by the auth service).
type LocalVerifier struct{ S *Signer }

func (v LocalVerifier) Verify(t string) (*Claims, error) {
	return verifyWith(t, func(kid string) *ecdsa.PublicKey {
		if kid == v.S.KID {
			return &v.S.Key.PublicKey
		}
		return nil
	}, v.S.Iss)
}

// RemoteVerifier verifies against a JWKS endpoint, caching keys and refetching on an unknown kid.
type RemoteVerifier struct {
	URL, Iss string
	Client   *http.Client
	mu       sync.RWMutex
	keys     map[string]*ecdsa.PublicKey
	fetched  time.Time
}

func NewRemoteVerifier(url, iss string) *RemoteVerifier {
	return &RemoteVerifier{URL: url, Iss: iss, Client: &http.Client{Timeout: 5 * time.Second}, keys: map[string]*ecdsa.PublicKey{}}
}

func (v *RemoteVerifier) Verify(t string) (*Claims, error) {
	return verifyWith(t, v.lookup, v.Iss)
}

func (v *RemoteVerifier) lookup(kid string) *ecdsa.PublicKey {
	v.mu.RLock()
	k, age := v.keys[kid], time.Since(v.fetched)
	v.mu.RUnlock()
	if k != nil && age < time.Hour {
		return k
	}
	if age > 10*time.Second { // never hammer the auth service
		_ = v.refresh()
		v.mu.RLock()
		k = v.keys[kid]
		v.mu.RUnlock()
	}
	return k
}

func (v *RemoteVerifier) refresh() error {
	resp, err := v.Client.Get(v.URL)
	v.mu.Lock()
	v.fetched = time.Now()
	v.mu.Unlock()
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var doc struct{ Keys []struct{ Kid, X, Y string } }
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return err
	}
	m := map[string]*ecdsa.PublicKey{}
	for _, k := range doc.Keys {
		xb, e1 := b64.DecodeString(k.X)
		yb, e2 := b64.DecodeString(k.Y)
		if e1 != nil || e2 != nil {
			continue
		}
		pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(xb), Y: new(big.Int).SetBytes(yb)}
		if pub.Curve.IsOnCurve(pub.X, pub.Y) {
			m[k.Kid] = pub
		}
	}
	v.mu.Lock()
	v.keys = m
	v.mu.Unlock()
	return nil
}
