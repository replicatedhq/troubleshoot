package updater

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCheckAndUpdateOffline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var output strings.Builder
		opts := Options{
			BinaryName:  "preflight",
			CurrentPath: "preflight",
			Printf:      func(f string, args ...any) { fmt.Fprintf(&output, f, args...) },
			HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				// Connection acquisition never completes.
				<-req.Context().Done()
				return nil, context.Cause(req.Context())
			})},
		}

		start := time.Now()
		require.NoError(t, checkAndUpdate(t.Context(), opts, "v1.0.0"))
		require.Equal(t, 2*time.Second, time.Since(start))
		require.Empty(t, output.String())
	})
}

func TestLookupAndDownloadHaveSeparateBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Exercise the default client timeouts without making real network requests.
		oldTransport := http.DefaultTransport
		defer func() { http.DefaultTransport = oldTransport }()
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.github.com" {
				time.Sleep(1500 * time.Millisecond)
				httptrace.ContextClientTrace(req.Context()).GotConn(httptrace.GotConnInfo{})
				time.Sleep(29 * time.Second)
				if err := context.Cause(req.Context()); err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v1.2.3"}`))}, nil
			}

			require.Nil(t, httptrace.ContextClientTrace(req.Context()))
			<-req.Context().Done()
			return nil, context.Cause(req.Context())
		})

		tag, err := getLatestTag(t.Context(), Options{}, defaultRepo)
		require.NoError(t, err)
		require.Equal(t, "v1.2.3", tag)

		start := time.Now()
		_, err = download(t.Context(), Options{}, "https://github.com/example.tar.gz")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 30*time.Second, time.Since(start))
	})
}

type stalledBody struct{ ctx context.Context }

func (b stalledBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, context.Cause(b.ctx)
}

func TestLookupTimeoutCoversRedirectsAndBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			trace := httptrace.ContextClientTrace(req.Context())
			if req.URL.Path != "/redirect" {
				time.Sleep(time.Second)
				trace.GotConn(httptrace.GotConnInfo{Reused: true})
				time.Sleep(10 * time.Second)
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"/redirect"}},
					Body:       http.NoBody,
				}, nil
			}
			trace.GotConn(httptrace.GotConnInfo{})
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(stalledBody{req.Context()})}, nil
		})}

		start := time.Now()
		_, err := getLatestTag(t.Context(), Options{HTTPClient: client}, defaultRepo)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 31*time.Second, time.Since(start))
	})
}

func TestLookupHonorsCallerLimits(t *testing.T) {
	for _, tt := range []struct {
		name          string
		clientTimeout time.Duration
		parentTimeout time.Duration
		cancel        bool
		want          time.Duration
		wantErr       error
	}{
		{"client timeout", 5 * time.Second, time.Minute, false, 5 * time.Second, context.DeadlineExceeded},
		{"parent deadline", time.Minute, 4 * time.Second, false, 4 * time.Second, context.DeadlineExceeded},
		{"parent cancellation", time.Minute, time.Minute, true, 0, context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tt.parentTimeout)
				defer cancel()
				client := &http.Client{
					Timeout: tt.clientTimeout,
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						httptrace.ContextClientTrace(req.Context()).GotConn(httptrace.GotConnInfo{})
						if tt.cancel {
							cancel()
						}
						<-req.Context().Done()
						return nil, context.Cause(req.Context())
					}),
				}

				start := time.Now()
				_, err := getLatestTag(ctx, Options{HTTPClient: client}, defaultRepo)
				require.ErrorIs(t, err, tt.wantErr)
				require.Equal(t, tt.want, time.Since(start))
				require.Equal(t, tt.clientTimeout, client.Timeout)
			})
		})
	}
}

func TestCheckAndUpdateLookupErrors(t *testing.T) {
	dialErr := &net.OpError{Op: "dial", Err: errors.New("network unreachable")}
	certErr := &tls.CertificateVerificationError{Err: errors.New("invalid certificate")}
	for _, tt := range []struct {
		err  error
		want string
	}{
		{&net.DNSError{Err: "no such host"}, ""},
		{dialErr, ""},
		{&net.OpError{Op: "proxyconnect", Err: dialErr}, ""},
		{certErr, "invalid certificate"},
		{&net.OpError{Op: "proxyconnect", Err: certErr}, "invalid certificate"},
		{nil, "403 Forbidden"},
	} {
		var output strings.Builder
		opts := Options{
			BinaryName:  "support-bundle",
			CurrentPath: "support-bundle",
			Printf:      func(f string, args ...any) { fmt.Fprintf(&output, f, args...) },
			HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				if tt.err != nil {
					return nil, tt.err
				}
				return &http.Response{StatusCode: http.StatusForbidden, Status: "403 Forbidden", Body: http.NoBody}, nil
			})},
		}
		require.NoError(t, checkAndUpdate(t.Context(), opts, "v1.0.0"))
		if tt.want == "" {
			require.Empty(t, output.String())
		} else {
			require.Contains(t, output.String(), tt.want)
		}
	}
}
