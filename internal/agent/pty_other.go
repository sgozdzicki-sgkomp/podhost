//go:build !linux

package agent

import "errors"

// Terminals are unsupported outside Linux (the agent only runs on Linux).
type ptySession struct{ done chan struct{} }

func startPTY(*Cred, []string, []string, uint16, uint16) (*ptySession, error) {
	return nil, errors.New("terminal requires Linux")
}
func (*ptySession) Read([]byte) (int, error)    { return 0, errors.New("unsupported") }
func (*ptySession) Write([]byte) (int, error)   { return 0, errors.New("unsupported") }
func (*ptySession) Resize(uint16, uint16) error { return errors.New("unsupported") }
func (p *ptySession) Done() <-chan struct{}     { return p.done }
func (*ptySession) exited() bool                { return true }
func (*ptySession) Close()                      {}
