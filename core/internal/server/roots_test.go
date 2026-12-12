package server

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"testing"
)

func TestEmbeddedAndroidTrustRootsArePinnedAndMerged(t *testing.T) {
	want := map[string]string{
		"ISRG Root X1": "96bcec06264976f37460779acf28c5a7cfe8a3c0aae11a8ffcee05c0bddf08c6",
		"ISRG Root X2": "69729b8e15a86efc177a57afb7171dfc64add28c2fca8cf1507e34453ccb1470",
	}
	rest := embeddedRootsPEM
	seen := map[string]bool{}
	for len(rest) > 0 {
		block, remaining := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = remaining
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(cert.Raw)
		fingerprint, ok := want[cert.Subject.CommonName]
		if !ok || hex.EncodeToString(sum[:]) != fingerprint {
			t.Fatalf("unexpected certificate %q fingerprint %x", cert.Subject.CommonName, sum)
		}
		if _, err := cert.Verify(x509.VerifyOptions{Roots: upstreamRootCAs()}); err != nil {
			t.Fatalf("%s was not appended to the system trust pool: %v", cert.Subject.CommonName, err)
		}
		seen[cert.Subject.CommonName] = true
	}
	if len(seen) != len(want) {
		t.Fatalf("embedded roots=%v", seen)
	}
}
