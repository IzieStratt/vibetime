// Command vibetime-server runs the central vibetime server.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/IzieStratt/vibetime/internal/gitev"
	"github.com/IzieStratt/vibetime/internal/server"
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	db := flag.String("db", "vibetime-server.db", "SQLite path")
	openSignup := flag.Bool("open-signup", false, "allow POST /api/v1/signup (dev only; production uses Hack Club login)")
	webhook := flag.String("webhook", "", "URL notified on submission status changes")
	webhookSecret := flag.String("webhook-secret", "", "sign webhooks with HMAC-SHA256 using this secret (or set WEBHOOK_SECRET, which keeps it out of the process list): each POST carries "+
		"X-Vibetime-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256 of \"<t>.<raw body>\">; receivers should recompute it and reject old t. Empty sends unsigned webhooks")
	trustProxy := flag.Bool("trust-proxy", false, "behind a reverse proxy: take the client address from the last X-Forwarded-For entry (used for the per-address live stream cap)")
	audit := flag.Float64("audit-rate", 0.05, "fraction of clean submissions still sent to human review")
	oauthBase := flag.String("oauth-base", "https://auth.hackclub.com", "OIDC provider base URL; login is enabled when OAUTH_CLIENT_ID is set (uses /oauth/authorize, /oauth/token, /oauth/userinfo); client id/secret from OAUTH_CLIENT_ID/OAUTH_CLIENT_SECRET")
	publicURL := flag.String("public-url", "", "this server's public URL, e.g. https://vibetime.hackclub.com (required, and https, when login is enabled; http only for localhost)")
	addReviewer := flag.String("add-reviewer", "", "create a reviewer account with this handle, print its token, and exit")
	flag.Parse()

	s, err := server.Open(*db)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	if *addReviewer != "" {
		tok, err := s.CreateUser(*addReviewer, true)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(tok)
		return
	}
	if *webhookSecret == "" {
		*webhookSecret = os.Getenv("WEBHOOK_SECRET")
	}
	pub := strings.TrimSuffix(*publicURL, "/")
	s.OpenSignup, s.Webhook, s.WebhookSecret, s.AuditRate, s.PublicURL, s.TrustProxy = *openSignup, *webhook, *webhookSecret, *audit, pub, *trustProxy
	if os.Getenv("OAUTH_CLIENT_ID") != "" && *oauthBase != "" {
		if err := server.CheckPublicURL(pub); err != nil {
			log.Fatal(err)
		}
		s.OAuth = &server.OAuth{ClientID: os.Getenv("OAUTH_CLIENT_ID"), ClientSecret: os.Getenv("OAUTH_CLIENT_SECRET"),
			AuthorizeURL: *oauthBase + "/oauth/authorize", TokenURL: *oauthBase + "/oauth/token", UserInfoURL: *oauthBase + "/oauth/userinfo",
			RedirectURL: pub + "/auth/callback"}
	}
	s.Git = &gitev.GitHub{Token: os.Getenv("GITHUB_TOKEN")}

	// No WriteTimeout: live streams are long-lived (they also clear their own deadlines).
	srv := &http.Server{Addr: *addr, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 60 * time.Second, IdleTimeout: 120 * time.Second}
	// Live (SSE) streams never finish on their own; end them when Shutdown starts.
	srv.RegisterOnShutdown(s.CloseLive)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe() }()
	log.Printf("vibetime-server on %s", *addr)
	select {
	case err := <-served:
		if err != nil && err != http.ErrServerClosed {
			log.Print(err)
			s.Close()
			os.Exit(1)
		}
		return
	case <-ctx.Done():
	}
	stop() // a second signal kills the process the default way
	log.Print("shutting down")
	c, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	// Shutdown returns once every handler has finished, so the deferred s.Close never closes
	// the database under a running request.
	if err := srv.Shutdown(c); err != nil {
		log.Printf("shutdown: %v; closing remaining connections", err)
		srv.Close()
	}
}
