package updater

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type offlineTransport struct{}

func (offlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestCheckAndUpdateOffline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct{ timeout, want time.Duration }{
			{30 * time.Second, time.Second},
			{0, time.Second},
			{250 * time.Millisecond, 250 * time.Millisecond},
		} {
			opts := Options{
				BinaryName:  "preflight",
				CurrentPath: "preflight",
				HTTPClient:  &http.Client{Transport: offlineTransport{}, Timeout: tc.timeout},
				Printf:      t.Errorf, // Offline checks should be silent.
			}

			start := time.Now()
			require.NoError(t, checkAndUpdate(t.Context(), opts, "v1.0.0"))
			require.Equal(t, tc.want, time.Since(start))
			require.Equal(t, tc.timeout, opts.HTTPClient.Timeout)
		}
	})
}

func TestLookupRespectsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	opts := Options{HTTPClient: &http.Client{Transport: offlineTransport{}}}
	_, err := getLatestTag(ctx, opts, defaultRepo)
	require.ErrorIs(t, err, context.Canceled)
}

func TestProxyConnectivityErrors(t *testing.T) {
	dial := &net.OpError{Op: "dial", Err: errors.New("network unreachable")}
	cert := &tls.CertificateVerificationError{Err: errors.New("invalid certificate")}
	require.True(t, isConnectivityError(&net.OpError{Op: "proxyconnect", Err: dial}))
	require.False(t, isConnectivityError(&net.OpError{Op: "proxyconnect", Err: cert}))
}
