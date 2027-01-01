package main

import (
	"encoding/json"
	"net/http"

	"github.com/pinksaucepasta/paperboat/shared/buildinfo"
)

// versionHandler answers GET/HEAD /version with the build's source commit and nothing else, so a release check can
// read which build a relay runs from its public WSS port. Anything else, including a websocket upgrade to /version,
// goes to next unchanged (the unauthenticated 401 of the relay stays what it is).
func versionHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path == "/version" && r.Header.Get("Upgrade") == "" {
			body, _ := json.Marshal(struct {
				Commit string `json:"commit"`
			}{buildinfo.Commit})
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			if r.Method == http.MethodGet {
				_, _ = w.Write(body)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}
