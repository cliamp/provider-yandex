// The plugin keeps the service client and sends HTTP through the player.
package httpclient

import (
	"bytes"
	"fmt"
	cliamp "github.com/cliamp/provider-yandex/sdk"
	"io"
	"net/http"
	"time"
)

const UserAgent = "cliamp"

type transport struct{}

func NewAPI(timeout time.Duration) *http.Client {
	return &http.Client{Transport: transport{}, Timeout: timeout}
}

var Streaming = NewAPI(0)

func (transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	headers := map[string]string{}
	for key := range req.Header {
		headers[key] = req.Header.Get(key)
	}
	if headers["User-Agent"] == "" {
		headers["User-Agent"] = UserAgent
	}
	data := map[string]any{"method": req.Method, "url": req.URL.String(), "headers": headers, "binary": true}
	if req.Body != nil {
		defer req.Body.Close()
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		data["body"] = string(body)
	}
	var out struct {
		Status  int
		Body    []byte
		Headers http.Header
	}
	if err := cliamp.Call("http.request", data, &out); err != nil {
		return nil, err
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: out.Status, Status: fmt.Sprintf("%d %s", out.Status, http.StatusText(out.Status)), Header: out.Headers, Body: io.NopCloser(bytes.NewReader(out.Body)), ContentLength: int64(len(out.Body)), Request: req}, nil
}
