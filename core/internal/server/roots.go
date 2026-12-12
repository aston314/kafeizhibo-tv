package server

import (
	"crypto/x509"
	_ "embed"
	"sync"
)

// Android 6 and Android 7.0 trust stores predate the ISRG roots used by
// Let's Encrypt. Append these pinned public roots without replacing system
// trust, so those Android versions can validate current source certificates.
//
//go:embed roots_isrg.crt
var embeddedRootsPEM []byte

var upstreamRootCAs = sync.OnceValue(func() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(embeddedRootsPEM)
	return pool
})
