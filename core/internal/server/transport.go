package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http2"
)

const maxUpstreamBody = 6 << 20

// Each source owns its connection pool. If a request stalls, one independent
// connection may race it; a successful replacement becomes the reusable pool.
// This also covers a response body stalling after its headers have arrived.
type recoveringTransport struct {
	mu         sync.Mutex
	current    http.RoundTripper
	spare      http.RoundTripper
	fresh      func() http.RoundTripper
	delay      time.Duration
	generation uint64
}

func newUpstreamClient() *http.Client {
	return &http.Client{Transport: &recoveringTransport{
		current: newUpstreamTransport(), fresh: func() http.RoundTripper { return newUpstreamTransport() },
		delay: 2500 * time.Millisecond,
	}}
}

// Binary CCTV media must bypass recoveringTransport: that adapter intentionally
// buffers and validates JSON responses for metadata APIs.
func newMediaUpstreamClient() *http.Client {
	transport := newUpstreamTransport()
	transport.DisableCompression = true
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if request.URL.Scheme != "https" || len(via) >= 5 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

func newUpstreamTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSClientConfig = &tls.Config{RootCAs: upstreamRootCAs()}
	transport.ForceAttemptHTTP2 = true
	transport.TLSHandshakeTimeout = 12 * time.Second
	transport.ResponseHeaderTimeout = 20 * time.Second
	transport.IdleConnTimeout = 5 * time.Minute
	transport.MaxIdleConns = 32
	transport.MaxIdleConnsPerHost = 6
	if h2, err := http2.ConfigureTransports(transport); err == nil {
		h2.ReadIdleTimeout = 30 * time.Second
		h2.PingTimeout = 10 * time.Second
	}

	return transport
}

type upstreamAttempt struct {
	response  *http.Response
	err       error
	transport http.RoundTripper
	recovery  bool
}

func (t *recoveringTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	retrySafe := req.Method == http.MethodGet
	if req.Method == http.MethodPost {
		retrySafe, _ = req.Context().Value(recoverySafePostKey{}).(bool)
	}
	if !retrySafe {
		t.mu.Lock()
		current := t.current
		t.mu.Unlock()
		return current.RoundTrip(req)
	}
	t.mu.Lock()
	primary := t.current
	generation := t.generation
	t.mu.Unlock()
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	results := make(chan upstreamAttempt, 2)
	start := func(transport http.RoundTripper, recovery bool) {
		go func() {
			started := time.Now()
			var phase atomic.Int32
			attemptTrace := &httptrace.ClientTrace{
				ConnectStart:         func(_, _ string) { phase.Store(1) },
				TLSHandshakeStart:    func() { phase.Store(2) },
				WroteRequest:         func(httptrace.WroteRequestInfo) { phase.Store(3) },
				GotFirstResponseByte: func() { phase.Store(4) },
			}
			attemptCtx := httptrace.WithClientTrace(ctx, attemptTrace)
			attemptRequest := req.Clone(attemptCtx)
			attemptRequest = withUpstreamProgressTrace(attemptRequest)
			if recovery && req.Body != nil {
				if req.GetBody == nil {
					results <- upstreamAttempt{err: errors.New("upstream retry body cannot be replayed"), transport: transport, recovery: true}
					return
				}
				body, bodyErr := req.GetBody()
				if bodyErr != nil {
					results <- upstreamAttempt{err: bodyErr, transport: transport, recovery: true}
					return
				}
				attemptRequest.Body = body
			}
			response, err := transport.RoundTrip(attemptRequest)
			if err == nil {
				body, readErr := io.ReadAll(io.LimitReader(upstreamProgressReader{Reader: response.Body, ctx: attemptCtx}, maxUpstreamBody+1))
				_ = response.Body.Close()
				if readErr == nil && len(body) > maxUpstreamBody {
					readErr = errors.New("upstream response too large")
				}
				if readErr == nil && response.StatusCode >= 200 && response.StatusCode < 300 && !json.Valid(body) {
					readErr = errors.New("invalid upstream JSON")
				}
				if readErr != nil {
					response, err = nil, readErr
				} else {
					response.Body = io.NopCloser(bytes.NewReader(body))
				}
			}
			if err != nil && req.Context().Err() != nil {
				err = context.Cause(req.Context())
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				// Only log the host and stage, never query strings, response
				// bodies, cookies or resolved media URLs.
				stage := []string{"dns", "connect", "tls", "headers", "body"}[phase.Load()]
				cause := "request"
				var networkError net.Error
				if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout()) {
					cause = "timeout"
				} else {
					var dnsError *net.DNSError
					var certificateError x509.UnknownAuthorityError
					switch {
					case errors.As(err, &dnsError):
						cause = "dns"
					case errors.As(err, &certificateError):
						cause = "tls-trust"
					}
				}
				log.Printf("upstream failure host=%s recovery=%v stage=%s cause=%s elapsed_ms=%d", req.URL.Hostname(), recovery, stage, cause, time.Since(started).Milliseconds())
			}
			results <- upstreamAttempt{response: response, err: err, transport: transport, recovery: recovery}
		}()
	}
	start(primary, false)
	timer := time.NewTimer(t.delay)
	defer timer.Stop()
	var recoveryPool http.RoundTripper
	beginRecovery := func() {
		t.mu.Lock()
		if t.generation == generation && t.spare == nil {
			if t.fresh != nil {
				t.spare = t.fresh()
			} else {
				t.spare = newUpstreamTransport()
			}
		}
		recoveryPool = t.spare
		t.mu.Unlock()
		if recoveryPool != nil {
			start(recoveryPool, true)
		}
	}
	pending := 1
	recoveryStarted := false
	var last upstreamAttempt
	for {
		select {
		case result := <-results:
			pending--
			if result.err == nil && result.response.StatusCode < 500 {
				if result.recovery {
					var retired http.RoundTripper
					t.mu.Lock()
					if t.generation == generation && t.spare == result.transport {
						retired = t.current
						t.current = t.spare
						t.spare = nil
						t.generation++
					}
					t.mu.Unlock()
					closeIdle(retired)
				}
				return result.response, nil
			}
			last = result
			if !recoveryStarted && req.Context().Err() == nil {
				timer.Stop()
				recoveryStarted = true
				beginRecovery()
				if recoveryPool != nil {
					pending++
				}
			}
			if pending == 0 {
				return last.response, last.err
			}
		case <-timer.C:
			if !recoveryStarted && req.Context().Err() == nil {
				recoveryStarted = true
				beginRecovery()
				if recoveryPool != nil {
					pending++
				}
			}
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

func withUpstreamProgressTrace(req *http.Request) *http.Request {
	ctx := req.Context()
	mark := func() { markUpstreamProgress(ctx) }
	return req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSDone:              func(httptrace.DNSDoneInfo) { mark() },
		ConnectStart:         func(string, string) { mark() },
		ConnectDone:          func(string, string, error) { mark() },
		TLSHandshakeStart:    mark,
		TLSHandshakeDone:     func(tls.ConnectionState, error) { mark() },
		GotConn:              func(httptrace.GotConnInfo) { mark() },
		WroteRequest:         func(httptrace.WroteRequestInfo) { mark() },
		GotFirstResponseByte: mark,
	}))
}

type upstreamProgressReader struct {
	io.Reader
	ctx context.Context
}

func (r upstreamProgressReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	if n > 0 {
		markUpstreamProgress(r.ctx)
	}
	return n, err
}

type recoverySafePostKey struct{}

func withRecoverySafePost(ctx context.Context) context.Context {
	return context.WithValue(ctx, recoverySafePostKey{}, true)
}

func closeIdle(transport http.RoundTripper) {
	if closer, ok := transport.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t *recoveringTransport) CloseIdleConnections() {
	t.mu.Lock()
	current, spare := t.current, t.spare
	t.mu.Unlock()
	closeIdle(current)
	if spare != current {
		closeIdle(spare)
	}
}
