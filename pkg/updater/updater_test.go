package updater

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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

func waitForCancellation(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestCheckAndUpdateOffline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var output strings.Builder
		opts := Options{
			BinaryName:  "preflight",
			CurrentPath: "preflight",
			Printf:      func(f string, args ...any) { fmt.Fprintf(&output, f, args...) },
			HTTPClient:  &http.Client{Transport: roundTripFunc(waitForCancellation)},
		}

		start := time.Now()
		require.NoError(t, checkAndUpdate(t.Context(), opts, "v1.0.0"))
		require.Equal(t, time.Second, time.Since(start))
		require.Zero(t, opts.HTTPClient.Timeout)
		require.Empty(t, output.String())
	})
}

func TestLookupAndDownloadHaveSeparateBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Reuse the default client with a fake transport for both requests.
		var opts Options
		opts.HTTPClient = opts.client()
		opts.HTTPClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.github.com" {
				time.Sleep(750 * time.Millisecond)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v1.2.3"}`))}, nil
			}
			return waitForCancellation(req)
		})

		tag, err := getLatestTag(t.Context(), opts, defaultRepo)
		require.NoError(t, err)
		require.Equal(t, "v1.2.3", tag)

		start := time.Now()
		_, err = download(t.Context(), opts, "https://github.com/example.tar.gz")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 30*time.Second, time.Since(start))
	})
}

type stalledBody struct{ ctx context.Context }

func (b stalledBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func TestLookupTimeoutCoversRedirectsAndBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path != "/redirect" {
				time.Sleep(500 * time.Millisecond)
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"/redirect"}},
					Body:       http.NoBody,
				}, nil
			}
			time.Sleep(250 * time.Millisecond)
			body := io.MultiReader(strings.NewReader(`{"tag_name":"v1.`), stalledBody{req.Context()})
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
		})}

		start := time.Now()
		_, err := getLatestTag(t.Context(), Options{HTTPClient: client}, defaultRepo)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, time.Second, time.Since(start))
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
		{"longer client timeout", time.Minute, time.Minute, false, time.Second, context.DeadlineExceeded},
		{"shorter client timeout", 250 * time.Millisecond, time.Minute, false, 250 * time.Millisecond, context.DeadlineExceeded},
		{"parent deadline", time.Minute, 250 * time.Millisecond, false, 250 * time.Millisecond, context.DeadlineExceeded},
		{"parent cancellation", time.Minute, time.Minute, true, 0, context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tt.parentTimeout)
				defer cancel()
				client := &http.Client{
					Timeout: tt.clientTimeout,
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						if tt.cancel {
							cancel()
						}
						return waitForCancellation(req)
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
