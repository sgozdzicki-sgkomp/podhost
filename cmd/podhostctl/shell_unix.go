//go:build !windows

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func watchTerminalResize(ctx context.Context, notify func()) func() {
	resized := make(chan os.Signal, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	signal.Notify(resized, syscall.SIGWINCH)
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-resized:
				notify()
			}
		}
	}()
	return func() {
		signal.Stop(resized)
		close(stop)
		<-done
	}
}
