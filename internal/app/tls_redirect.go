package app

import (
	"net"
	"net/http"
	"strconv"
	"strings"
)

// tlsRedirectHandler answers every plain HTTP request with 308 pointing at the
// same path on the HTTPS listener. It runs no business logic, sets no cookies,
// trusts no forwarded headers, and validates the Host shape before reusing it,
// so the plaintext side stays a pure signpost.
func tlsRedirectHandler(tlsPort int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := r.Host
		if host, port, err := net.SplitHostPort(target); err == nil {
			if _, convErr := strconv.Atoi(port); convErr != nil {
				http.Error(w, "Invalid Host header", http.StatusBadRequest)
				return
			}
			target = host
		}
		if ip := net.ParseIP(target); ip == nil && !validHostname(target) {
			http.Error(w, "Invalid Host header", http.StatusBadRequest)
			return
		}
		authority := target
		if tlsPort != 443 {
			authority = net.JoinHostPort(target, strconv.Itoa(tlsPort))
		}
		requestURI := r.URL.RequestURI()
		if !strings.HasPrefix(requestURI, "/") {
			// Absolute-form or malformed target: keep only the sanitized path.
			requestURI = "/"
		}
		http.Redirect(w, r, "https://"+authority+requestURI, http.StatusPermanentRedirect)
	})
}
