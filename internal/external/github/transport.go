package github

import (
	"net/http"
	"time"
)

const (
	defaultMaxIdleConns          = 64
	defaultMaxIdleConnsPerHost   = 32
	defaultIdleConnTimeout       = 90 * time.Second
	defaultTLSHandshakeTimeout   = 10 * time.Second
	defaultResponseHeaderTimeout = 15 * time.Second
	defaultHTTP2SendPingTimeout  = 30 * time.Second
	defaultHTTP2PingTimeout      = 10 * time.Second
)

func noAutoRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// configuredTransport builds the shared default transport from base. A
// non-*http.Transport base falls back to an equivalent transport with
// ProxyFromEnvironment.
func configuredTransport(base http.RoundTripper) *http.Transport {
	var transport *http.Transport
	if cloned, ok := base.(*http.Transport); ok {
		transport = cloned.Clone()
	} else {
		transport = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	transport.MaxIdleConns = defaultMaxIdleConns
	transport.MaxIdleConnsPerHost = defaultMaxIdleConnsPerHost
	transport.IdleConnTimeout = defaultIdleConnTimeout
	transport.TLSHandshakeTimeout = defaultTLSHandshakeTimeout
	transport.ResponseHeaderTimeout = defaultResponseHeaderTimeout
	http2 := http.HTTP2Config{}
	if transport.HTTP2 != nil {
		http2 = *transport.HTTP2
	}
	http2.SendPingTimeout = defaultHTTP2SendPingTimeout
	http2.PingTimeout = defaultHTTP2PingTimeout
	transport.HTTP2 = &http2
	return transport
}

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Transport:     configuredTransport(http.DefaultTransport),
		Timeout:       0,
		CheckRedirect: noAutoRedirect,
	}
}
