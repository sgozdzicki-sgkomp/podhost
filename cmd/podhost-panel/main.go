// podhost-panel is the web panel (sign-in, account listing, limits, and passwords),
// running as the unprivileged "podhost" user. It communicates with the system only through podhost-agent.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sgozdzicki-sgkomp/podhost/internal/panel"
)

var version = "dev"

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envDuration(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			log.Fatalf("%s: %v", k, err)
		}
		return d
	}
	return def
}

func main() {
	listen := flag.String("listen", env("PODHOST_PANEL_LISTEN", "127.0.0.1:8080"), "listen address")
	socket := flag.String("agent-socket", env("PODHOST_AGENT_SOCKET", "/run/podhost/agent.sock"), "agent socket path")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}

	cfg := panel.DefaultConfig()
	cfg.Version = version
	cfg.SessionIdle = envDuration("PODHOST_PANEL_SESSION_IDLE", cfg.SessionIdle)
	cfg.SessionMax = envDuration("PODHOST_PANEL_SESSION_MAX", cfg.SessionMax)
	cfg.SecureCookies = env("PODHOST_PANEL_SECURE_COOKIES", cfg.SecureCookies)
	cfg.TrustProxy = env("PODHOST_PANEL_TRUST_PROXY", "false") == "true"

	client := panel.NewClient(*socket)
	srv, err := panel.NewServer(cfg, client)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv.StartGC(ctx)

	httpSrv := &http.Server{
		Addr:              *listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second, // account creation may take a while
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shCtx)
	}()

	if err := client.Healthy(ctx); err != nil {
		log.Printf("WARNING: agent (%s) is unavailable: %v", *socket, err)
	}
	log.Printf("podhost-panel %s listening on http://%s (agent: %s)", version, *listen, *socket)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
