package ipc

import (
	"context"
	"io"
	"sync"
)

// StdioConn adapts unidirectional streams into an io.ReadWriteCloser for stdio JSON-RPC 2.0.
// Callers must write only protocol frames to out and direct diagnostic logs to stderr.
type StdioConn struct {
	in             io.Reader
	out            io.Writer
	closeWriteOnce sync.Once
	closeOnce      sync.Once
	closeFn        func() error
}

func NewStdioConn(in io.Reader, out io.Writer) *StdioConn {
	return &StdioConn{in: in, out: out}
}

func NewStdioConnWithClose(in io.Reader, out io.Writer, closeFn func() error) *StdioConn {
	return &StdioConn{in: in, out: out, closeFn: closeFn}
}

func (s *StdioConn) Read(p []byte) (int, error) {
	return s.in.Read(p)
}

func (s *StdioConn) Write(p []byte) (int, error) {
	return s.out.Write(p)
}

// CloseWrite closes out once if it implements io.Closer, signaling EOF without stopping reads.
func (s *StdioConn) CloseWrite() error {
	var err error
	s.closeWriteOnce.Do(func() {
		if c, ok := s.out.(io.Closer); ok {
			err = c.Close()
		}
	})
	return err
}

func (s *StdioConn) Close() error {
	var err error
	s.closeOnce.Do(func() {
		if s.closeFn != nil {
			err = s.closeFn()
		}
	})
	return err
}

func ServeStdio(ctx context.Context, srv *Server, in io.Reader, out io.Writer) error {
	return srv.ServeConn(ctx, NewStdioConn(in, out))
}
