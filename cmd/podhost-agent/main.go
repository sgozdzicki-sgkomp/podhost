// podhost-agent is a privileged (root) daemon that performs a narrow, allowlisted
// set of account operations (useradd, subuid/subgid, linger, and cgroup limits).
// The panel communicates with it over a Unix socket; peers are verified with SO_PEERCRED.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

var version = "dev"

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	socket := flag.String("socket", env("PODHOST_AGENT_SOCKET", "/run/podhost/agent.sock"), "Unix socket path")
	panelUser := flag.String("panel-user", env("PODHOST_PANEL_USER", "podhost"), "panel user allowed to use the agent (in addition to root)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}

	cfg, err := agent.ConfigFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("configuration: %v", err)
	}
	if os.Geteuid() != 0 {
		log.Printf("WARNING: agent is not running as root; account operations will fail")
	}
	runner := agent.ExecRunner{}
	mgr := agent.NewManager(cfg, runner)
	if cfg.ProxyType != "none" {
		if err := mgr.ReconcileProxyRoutes(context.Background()); err != nil {
			log.Printf("WARNING: reverse proxy routes could not be reconciled: %v", err)
		}
	}

	allowed := []uint32{0}
	if uid, err := agent.LookupUID(context.Background(), runner, *panelUser); err != nil {
		log.Printf("WARNING: panel user %q was not found (%v); only root will have access", *panelUser, err)
	} else {
		allowed = append(allowed, uid)
	}

	// Create the socket with umask 0117 so it has mode 0660 from the start.
	old := syscall.Umask(0o117)
	_ = os.Remove(*socket)
	ln, err := net.Listen("unix", *socket)
	syscall.Umask(old)
	if err != nil {
		log.Fatal(err)
	}

	srv := agent.NewServer(mgr, allowed...).HTTPServer()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()

	log.Printf("podhost-agent %s: socket %s, allowed UIDs %v, managed account range %d-%d",
		version, *socket, allowed, cfg.UIDMin, cfg.UIDMax)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
