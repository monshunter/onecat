package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"time"

	"github.com/monshunter/onecat/internal/localstate"
)

const (
	caLifetime          = 10 * 365 * 24 * time.Hour
	serverLifetime      = 90 * 24 * time.Hour
	serverRenewalWindow = 30 * 24 * time.Hour
)

type Material struct {
	CACertificate     []byte
	ServerCertificate []byte
	ServerKey         []byte
	Rotated           bool
}

func Ensure(paths localstate.Paths, gatewayID, serverName string, now time.Time) (Material, error) {
	caCertificate, caKey, err := loadCA(paths)
	if errors.Is(err, os.ErrNotExist) {
		caCertificate, caKey, err = createCA(gatewayID, now)
		if err != nil {
			return Material{}, err
		}
		if err := writePrivateKey(paths.CAKey, caKey); err != nil {
			return Material{}, err
		}
		if err := localstate.AtomicWrite(paths.CACertificate, encodeCertificate(caCertificate.Raw), 0o644); err != nil {
			return Material{}, err
		}
	} else if err != nil {
		return Material{}, err
	}
	if now.Add(serverLifetime).After(caCertificate.NotAfter) {
		return Material{}, errors.New("gateway CA expires too soon to issue a server certificate")
	}

	serverCertificatePEM, serverKeyPEM, valid := loadValidServer(paths, caCertificate, serverName, now)
	rotated := false
	if !valid {
		serverCertificate, serverKey, createErr := createServerCertificate(caCertificate, caKey, serverName, now)
		if createErr != nil {
			return Material{}, createErr
		}
		serverCertificatePEM = encodeCertificate(serverCertificate.Raw)
		serverKeyPEM, err = encodePrivateKey(serverKey)
		if err != nil {
			return Material{}, err
		}
		if err := localstate.AtomicWrite(paths.ServerCertificate, serverCertificatePEM, 0o644); err != nil {
			return Material{}, err
		}
		if err := localstate.AtomicWrite(paths.ServerKey, serverKeyPEM, 0o600); err != nil {
			return Material{}, err
		}
		rotated = true
	}

	return Material{
		CACertificate:     encodeCertificate(caCertificate.Raw),
		ServerCertificate: serverCertificatePEM,
		ServerKey:         serverKeyPEM,
		Rotated:           rotated,
	}, nil
}

func loadCA(paths localstate.Paths) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certificatePEM, certificateErr := os.ReadFile(paths.CACertificate)
	keyPEM, keyErr := os.ReadFile(paths.CAKey)
	if errors.Is(certificateErr, os.ErrNotExist) && errors.Is(keyErr, os.ErrNotExist) {
		return nil, nil, os.ErrNotExist
	}
	if certificateErr != nil || keyErr != nil {
		return nil, nil, fmt.Errorf("gateway CA identity is incomplete: certificate=%v key=%v", certificateErr, keyErr)
	}
	certificate, err := parseCertificate(certificatePEM)
	if err != nil {
		return nil, nil, fmt.Errorf("parse gateway CA certificate: %w", err)
	}
	key, err := parsePrivateKey(keyPEM)
	if err != nil {
		return nil, nil, fmt.Errorf("parse gateway CA key: %w", err)
	}
	publicKey, ok := certificate.PublicKey.(*ecdsa.PublicKey)
	if !ok || !publicKey.Equal(&key.PublicKey) || !certificate.IsCA {
		return nil, nil, errors.New("gateway CA certificate and key do not form a valid CA identity")
	}
	return certificate, key, nil
}

func createCA(gatewayID string, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "OneCat gateway " + gatewayID + " CA"},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(caLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	return certificate, key, nil
}

func createServerCertificate(ca *x509.Certificate, caKey *ecdsa.PrivateKey, serverName string, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: serverName},
		DNSNames:     []string{serverName},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     now.Add(serverLifetime),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	return certificate, key, nil
}

func loadValidServer(paths localstate.Paths, ca *x509.Certificate, serverName string, now time.Time) ([]byte, []byte, bool) {
	certificatePEM, err := os.ReadFile(paths.ServerCertificate)
	if err != nil {
		return nil, nil, false
	}
	keyPEM, err := os.ReadFile(paths.ServerKey)
	if err != nil {
		return nil, nil, false
	}
	certificate, err := parseCertificate(certificatePEM)
	if err != nil || certificate.NotAfter.Before(now.Add(serverRenewalWindow)) {
		return nil, nil, false
	}
	key, err := parsePrivateKey(keyPEM)
	if err != nil {
		return nil, nil, false
	}
	publicKey, ok := certificate.PublicKey.(*ecdsa.PublicKey)
	if !ok || !publicKey.Equal(&key.PublicKey) {
		return nil, nil, false
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if _, err := certificate.Verify(x509.VerifyOptions{Roots: roots, DNSName: serverName, CurrentTime: now}); err != nil {
		return nil, nil, false
	}
	return certificatePEM, keyPEM, true
}

func writePrivateKey(path string, key *ecdsa.PrivateKey) error {
	encoded, err := encodePrivateKey(key)
	if err != nil {
		return err
	}
	return localstate.AtomicWrite(path, encoded, 0o600)
}

func encodePrivateKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func parsePrivateKey(data []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("invalid private key PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	ecdsaKey, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not ECDSA")
	}
	return ecdsaKey, nil
}

func encodeCertificate(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func parseCertificate(data []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("invalid certificate PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}
