// podhost-agent: uprzywilejowany demon (root) wykonujący wąski, whitelistowany
// zestaw operacji na kontach (useradd, subuid/subgid, linger, limity cgroup).
// Panel rozmawia z nim po gnieździe unixowym; peer jest weryfikowany przez SO_PEERCRED.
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
	socket := flag.String("socket", env("PODHOST_AGENT_SOCKET", "/run/podhost/agent.sock"), "ścieżka gniazda unixowego")
	panelUser := flag.String("panel-user", env("PODHOST_PANEL_USER", "podhost"), "użytkownik panelu, który może używać agenta (oprócz roota)")
	showVersion := flag.Bool("version", false, "wypisz wersję i zakończ")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}

	cfg, err := agent.ConfigFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("konfiguracja: %v", err)
	}
	if os.Geteuid() != 0 {
		log.Printf("OSTRZEŻENIE: agent nie działa jako root, operacje na kontach się nie powiodą")
	}
	runner := agent.ExecRunner{}
	mgr := agent.NewManager(cfg, runner)

	allowed := []uint32{0}
	if uid, err := agent.LookupUID(context.Background(), runner, *panelUser); err != nil {
		log.Printf("OSTRZEŻENIE: nie znaleziono użytkownika panelu %q (%v) – dostęp tylko dla roota", *panelUser, err)
	} else {
		allowed = append(allowed, uid)
	}

	// Gniazdo tworzone z umask 0117 => 0660 od początku (bez okna z luźniejszymi prawami).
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

	log.Printf("podhost-agent %s: gniazdo %s, UID-y z dostępem %v, zakres kont %d-%d",
		version, *socket, allowed, cfg.UIDMin, cfg.UIDMax)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
