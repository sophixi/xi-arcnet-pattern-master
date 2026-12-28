// Package web is how this program reaches the internet.
package web

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"sync"
	"time"

	"golang.org/x/crypto/x509roots/fallback/bundle"
)

// Transport trusts what Windows trusts plus Mozilla's list: a show PC that is mostly offline can miss a certificate
// that GitHub or XI Booking uses.
var Transport = sync.OnceValue(func() *http.Transport {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	for r := range bundle.Roots() {
		if c, err := x509.ParseCertificate(r.Certificate); err == nil && r.Constraint == nil {
			pool.AddCert(c)
		}
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: pool}
	return t
})

// Client gives up after the timeout (0 = never).
func Client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: Transport(), Timeout: timeout}
}
