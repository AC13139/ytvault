package api

import (
	"log"
	"net/http"
	"time"
)

func withJSONLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		// The path is quoted: it is attacker-controlled and the HTTP server
		// percent-decodes it, so a client can put a newline into it and
		// forge a log entry (CWE-117).
		log.Printf("method=%s path=%q duration=%s", r.Method, r.URL.Path, time.Since(start))
	})
}
