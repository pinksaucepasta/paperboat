package main

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func publicIngressHandler(infrastructureHost, healthAddress string, next http.Handler, reporter *reporting.Reporter) http.Handler {
	configure := func(target *url.URL) *httputil.ReverseProxy {
		proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			// ReverseProxy drops the caller's forwarding headers before Rewrite; keep them and append the peer
			// to X-Forwarded-For, as the Director form did.
			for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if value, ok := pr.In.Header[name]; ok {
					pr.Out.Header[name] = value
				}
			}
			if peer, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil {
				if prior := pr.In.Header["X-Forwarded-For"]; len(prior) > 0 {
					peer = strings.Join(prior, ", ") + ", " + peer
				}
				pr.Out.Header.Set("X-Forwarded-For", peer)
			}
		}}
		proxy.ModifyResponse = func(response *http.Response) error {
			httpaccess.MarkUpstream(response.Request.Context())
			reporter.RecoverStreak(target.Host, "upstream_request")
			return nil
		}
		proxy.ErrorLog = log.New(io.Discard, "", 0)
		proxy.ErrorHandler = func(writer http.ResponseWriter, request *http.Request, err error) {
			// Our own service behind this edge failed (not a customer's app): one event per streak of its upstream.
			if request.Context().Err() == nil {
				reporter.FailStreak(request.Context(), target.Host, "upstream_request", err)
			}
			http.Error(writer, "Paperboat could not forward the request to the service. Wait a moment and try again.", http.StatusBadGateway)
		}
		return proxy
	}
	healthURL := &url.URL{Scheme: "http", Host: healthAddress}
	healthProxy := configure(healthURL)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		host := request.Host
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}
		host = strings.ToLower(host)
		if host == infrastructureHost {
			if request.URL.Path == "/healthz" {
				healthProxy.ServeHTTP(writer, request)
				return
			}
			// The build's source commit and nothing else, for the release's fleet check.
			if request.URL.Path == "/version" && (request.Method == http.MethodGet || request.Method == http.MethodHead) {
				body, _ := json.Marshal(struct {
					Commit string `json:"commit"`
				}{buildinfo.Commit})
				writer.Header().Set("Content-Type", "application/json")
				writer.Header().Set("Cache-Control", "no-store")
				if request.Method == http.MethodGet {
					_, _ = writer.Write(body)
				}
				return
			}
			http.NotFound(writer, request)
			return
		}
		next.ServeHTTP(writer, request)
	})
}
