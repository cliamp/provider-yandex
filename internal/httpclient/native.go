//go:build !wasip1

package httpclient

import (
	"net/http"
	"time"
)

const UserAgent = "cliamp"

type transport struct{}

func (transport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if r.Header.Get("User-Agent") == "" {
		r.Header.Set("User-Agent", UserAgent)
	}
	return http.DefaultTransport.RoundTrip(r)
}
func NewAPI(t time.Duration) *http.Client { return &http.Client{Timeout: t, Transport: transport{}} }

var Streaming = NewAPI(0)
