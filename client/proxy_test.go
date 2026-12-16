package client

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
)

func TestExtraH2ALPN(t *testing.T) {
	const proto = "custom-h2"
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.TLS.NegotiatedProtocol != proto {
			w.WriteHeader(400)
		}
	}))
	srv.TLS = &tls.Config{NextProtos: []string{proto}}
	srv.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
		proto: func(_ *http.Server, c *tls.Conn, h http.Handler) {
			new(http2.Server).ServeConn(c, &http2.ServeConnOpts{Handler: h})
		},
	}
	srv.StartTLS()
	defer srv.Close()
	cl := srv.Client()
	cfg := cl.Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.NextProtos = []string{proto}
	tr, err := createTransport(cfg, false, []string{proto})
	require.NoError(t, err)
	cl.Transport = tr
	defer cl.CloseIdleConnections()
	for i := range 3 {
		if i == 2 {
			cl.CloseIdleConnections()
		}
		resp, err := cl.Get(srv.URL)
		require.NoError(t, err)
		_, err = io.Copy(io.Discard, resp.Body)
		require.NoError(t, resp.Body.Close())
		require.NoError(t, err)
		require.Equal(t, 200, resp.StatusCode)
	}
}
