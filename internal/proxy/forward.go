package proxy

import (
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strings"
)

func (h *Handler) newReverseProxy(transport http.RoundTripper) http.Handler {
	return &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(h.upstream)
			pr.Out.Host = pr.In.Host
			// Keep the original query string, including order and duplicates.
			// The raw forwarding path does not interpret query parameters.
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			if h.upstream.RawQuery != "" {
				pr.Out.URL.RawQuery = h.upstream.RawQuery
				if pr.In.URL.RawQuery != "" {
					pr.Out.URL.RawQuery += "&" + pr.In.URL.RawQuery
				}
			}
			h.forwardHeaders(pr.Out.Header, pr.In)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			writeKeyError(w, http.StatusBadGateway, "Sub2API is unavailable")
		},
	}
}

func (h *Handler) forwardHeaders(dst http.Header, r *http.Request) {
	// ReverseProxy removes forwarding headers before Rewrite. Restore the
	// ingress proxy's values, then extend its existing X-Forwarded-For chain.
	for key, values := range r.Header {
		if forwardingHeader(key) {
			dst[key] = append([]string(nil), values...)
		}
	}
	peer, ok := peerIP(r.RemoteAddr)
	if ok {
		chain := strings.Join(r.Header.Values("X-Forwarded-For"), ", ")
		client := peer
		if chain != "" {
			first, _, _ := strings.Cut(chain, ",")
			if addr, err := netip.ParseAddr(strings.TrimSpace(first)); err == nil {
				client = addr.Unmap()
			}
			chain += ", "
		}
		dst.Set("X-Forwarded-For", chain+peer.String())
		if dst.Get("X-Real-IP") == "" {
			dst.Set("X-Real-IP", client.String())
		}
	}
	if dst.Get("X-Forwarded-Host") == "" {
		dst.Set("X-Forwarded-Host", r.Host)
	}
	if dst.Get("X-Forwarded-Proto") == "" {
		dst.Set("X-Forwarded-Proto", requestScheme(r))
	}
}

func peerIP(remoteAddr string) (netip.Addr, bool) {
	if addrPort, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return addrPort.Addr().Unmap(), true
	}
	addr, err := netip.ParseAddr(remoteAddr)
	return addr.Unmap(), err == nil
}

func forwardingHeader(key string) bool {
	key = strings.ToLower(key)
	return strings.HasPrefix(key, "x-forwarded-") || key == "forwarded" || key == "x-real-ip" || key == "cf-connecting-ip" || key == "true-client-ip" || key == "x-client-ip"
}

func removeHopHeaders(header http.Header) {
	for _, value := range header.Values("Connection") {
		for _, name := range strings.Split(value, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}
	for name := range header {
		if isHopByHopHeader(name) {
			header.Del(name)
		}
	}
}
