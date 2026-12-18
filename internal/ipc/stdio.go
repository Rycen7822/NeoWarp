package ipc

import (
	"context"
	"io"
	"sync"
)

// StdioConn adapts a pair of unidirectional streams (typically os.Stdin and
// os.Stdout) into an io.ReadWriteCloser for stdio JSON-RPC 2.0 mode.
// Callers must ensure only protocol frames are written to out; all diagnostic
// logs belong on stderr.
type StdioConn struct {
	in             io.Reader
	out            io.Writer
	closeWriteOnce sync.Once
	closeOnce      sync.Once
	closeFn        func() error
}

// NewStdioConn wraps in and out as a protocol-only stdio transport.
func NewStdioConn(in io.Reader, out io.Writer) *StdioConn {
	return &StdioConn{in: in, out: out}
}

// NewStdioConnWithClose wraps in and out with an optional close hook.
func NewStdioConnWithClose(in io.Reader, out io.Writer, closeFn func() error) *StdioConn {
	return &StdioConn{in: in, out: out, closeFn: closeFn}
}

// Read reads protocol bytes from the input stream.
func (s *StdioConn) Read(p []byte) (int, error) {
	return s.in.Read(p)
}

// Write writes protocol bytes to the output stream.
func (s *StdioConn) Write(p []byte) (int, error) {
	return s.out.Write(p)
}

// CloseWrite closes the output stream once when it implements io.Closer,
// allowing half-close EOF signaling without interrupting inbound reads.
func (s *StdioConn) CloseWrite() error {
	var err error
	s.closeWriteOnce.Do(func() {
		if c, ok := s.out.(io.Closer); ok {
			err = c.Close()
		}
	})
	return err
}

// Close invokes the configured close hook at most once.
func (s *StdioConn) Close() error {
	var err error
	s.closeOnce.Do(func() {
		if s.closeFn != nil {
			err = s.closeFn()
		}
	})
	return err
}

// ServeStdio serves JSON-RPC 2.0 requests on in/out until EOF or ctx cancel.
func ServeStdio(ctx context.Context, srv *Server, in io.Reader, out io.Writer) error {
	return srv.ServeConn(ctx, NewStdioConn(in, out))
}
