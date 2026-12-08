package web

import (
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// The Host and cross-site checks follow github.com/zoolcoder/toolshell/guard, ported rather than
// imported so the binary keeps its single dependency.

// guard keeps the pages local. Every request needs a loopback Host (or the address serve listens
// on), which a DNS-rebinding page cannot send, and every write must come from the dashboard itself.
// With api_token set, /api/, /mcp and /calendar.ics skip the Host check: they demand the token or
// the feed key themselves, so tunnels and n8n in Docker keep working. These checks stop browsers;
// a tunnel that rewrites Host, or a raw port forward, still needs its own access control.
func (v *server) guard(h http.Handler, listenHost string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(r.Host, listenHost) && !v.tokenRoute(r) {
			http.Error(w, "forbidden: open the dashboard on 127.0.0.1 or localhost", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && isCrossSite(r) {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// tokenRoute reports a route that checks api_token on its own. Unclean paths are left out, so
// /api/../jobs/1 cannot borrow the exemption on its way to a redirect.
func (v *server) tokenRoute(r *http.Request) bool {
	p := r.URL.Path
	if v.cfg.APIToken == "" || path.Clean(p) != p {
		return false
	}
	return strings.HasPrefix(p, "/api/") || p == "/mcp" || p == "/calendar.ics"
}

// fromDashboard reports a call from the dashboard's own script, which sends X-ScoutJobs. Another
// site cannot add that header without a CORS preflight, which the dashboard never answers, and an
// <img> to a LAN address carries neither Origin nor Sec-Fetch-Site for isCrossSite to see.
func fromDashboard(r *http.Request) bool {
	return r.Header.Get("X-ScoutJobs") != "" && !isCrossSite(r)
}

// isCrossSite reports whether another site started the request. Sec-Fetch-Site wins when present:
// under a strict referrer policy a same-origin form still sends Origin: null. same-site is refused
// too, since another port on this machine is the same site. Without it, an Origin naming another
// host is enough to refuse.
func isCrossSite(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site != "same-origin" && site != "none"
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	return err != nil || u.Host != r.Host
}

// hostAllowed reports whether the browser addressed the dashboard by a name that cannot be an
// attacker's: the listen address itself, localhost, or a loopback literal, which no public DNS
// name can be. 0.0.0.0 and [::] pass too when serve binds every interface, since it prints that
// address. A local process can forge Host, but it already has the port.
func hostAllowed(host, listenHost string) bool {
	if listenHost != "" && host == listenHost {
		return true
	}
	name := host
	if h, port, err := net.SplitHostPort(host); err == nil {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
		name = h
	}
	name = strings.Trim(name, "[]")
	if strings.EqualFold(name, "localhost") {
		return true
	}
	ip := net.ParseIP(name)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified() && unspecified(listenHost))
}

func unspecified(hostport string) bool {
	h, _, err := net.SplitHostPort(hostport)
	if err != nil {
		return false
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsUnspecified()
}
