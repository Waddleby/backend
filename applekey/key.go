// Package applekey signs the short-lived tokens that Apple's services accept
// from a developer account.
package applekey

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"maps"
)

type Key struct {
	Team, ID string
	private  *ecdsa.PrivateKey
}

// Parse reads the .p8 file from the developer account.
func Parse(team, id, file string) (*Key, error) {
	block, _ := pem.Decode([]byte(file))
	if team == "" || id == "" || block == nil {
		return nil, errors.New("missing Apple team, key ID or private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	private, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok || private.Curve != elliptic.P256() {
		return nil, errors.New("expected an Apple P-256 signing key")
	}
	return &Key{team, id, private}, nil
}

// Sign adds the key and the team to the given header and claims.
func (k *Key) Sign(header map[string]string, claims map[string]any) (string, error) {
	h := map[string]string{"alg": "ES256", "kid": k.ID}
	maps.Copy(h, header)
	c := map[string]any{"iss": k.Team}
	maps.Copy(c, claims)
	enc := base64.RawURLEncoding.EncodeToString
	head, _ := json.Marshal(h, json.Deterministic(true))
	body, err := json.Marshal(c, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	message := enc(head) + "." + enc(body)
	digest := sha256.Sum256([]byte(message))
	r, s, err := ecdsa.Sign(rand.Reader, k.private, digest[:])
	if err != nil {
		return "", err
	}
	var sig [64]byte
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return message + "." + enc(sig[:]), nil
}
