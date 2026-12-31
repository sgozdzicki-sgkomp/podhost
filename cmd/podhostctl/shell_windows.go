//go:build windows

package main

import "context"

func watchTerminalResize(context.Context, func()) func() {
	return func() {}
}
