// Package pgproxy sits between a program and a Postgres database, records the
// statements that go through, and can make one of them fail.
package pgproxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/OMD-123/failsweep/internal/pgwire"
	"github.com/OMD-123/failsweep/internal/sqltext"
)

// Fault is one way a database call can fail.
type Fault string

const (
	None      Fault = ""
	Drop      Fault = "drop"       // the connection closes before the database sees the call
	LostReply Fault = "lost-reply" // the database does the work, then the connection closes
	Error     Fault = "error"      // the database answers with an error
	Hang      Fault = "hang"       // no answer ever comes
)

// The error that the Error fault gives: what Postgres says when a statement
// takes longer than its time limit.
const (
	ErrorCode = "57014"
	ErrorText = "canceling statement due to statement timeout (failsweep)"
)

// ErrorMessage returns the simulated Postgres diagnostic for an error fault.
// Older recordings do not carry a SQLSTATE and replay as statement timeouts.
func ErrorMessage(code string) string {
	switch code {
	case "", ErrorCode:
		return ErrorText
	case "40001":
		return "could not serialize access due to concurrent update (failsweep)"
	case "40P01":
		return "deadlock detected (failsweep)"
	}
	return ""
}

// Target picks one call: the Nth time that this shape is run.
type Target struct {
	Shape    string `json:"sql"`
	Nth      int    `json:"nth"`
	Fault    Fault  `json:"fault"`
	SQLState string `json:"sqlstate,omitempty"`
}

// Call is one statement that went through the proxy.
type Call struct {
	Conn  int          `json:"conn"`
	Batch int          `json:"batch"` // statements sent together, for one connection
	Shape string       `json:"sql"`
	Kind  sqltext.Kind `json:"kind"`
	Name  string       `json:"savepoint,omitempty"`
	Nth   int          `json:"nth"`
	InTx  bool         `json:"inTx,omitempty"`

	Tag       string `json:"tag,omitempty"`       // what the database says it did, such as "INSERT 0 1"
	ErrCode   string `json:"errCode,omitempty"`   // the error code from the database
	Delivered bool   `json:"delivered,omitempty"` // the program received the answer
	Injected  Fault  `json:"injected,omitempty"`
}

// Address says where a database listens.
type Address struct{ Network, Addr string }

func (a Address) dial() (net.Conn, error) { return net.DialTimeout(a.Network, a.Addr, 10*time.Second) }

// Proxy forwards connections to one database.
type Proxy struct {
	upstream Address
	ln       net.Listener

	mu       sync.Mutex
	run      int // goes up at every Reset; older connections no longer count
	target   *Target
	applied  bool
	calls    []*Call
	counts   map[string]int
	nextConn int
	open     map[net.Conn]struct{}
	keys     map[string]*session // by the key that cancels them
	problems []string
	active   int
	served   int
}

// Start listens on listen, which must be an address of this computer.
func Start(listen string, upstream Address) (*Proxy, error) {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("refusing to listen on %s: the proxy has no password of its own, so only this computer may reach it", listen)
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	p := &Proxy{upstream: upstream, ln: ln}
	p.clear(nil)
	go p.accept()
	return p, nil
}

func (p *Proxy) accept() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		go p.serve(c)
	}
}

// Addr is the address that the program should connect to.
func (p *Proxy) Addr() string { return p.ln.Addr().String() }

// Close stops the proxy and every connection through it.
func (p *Proxy) Close() {
	p.ln.Close()
	p.Reset(nil)
}

// clear needs the lock, except in Start.
func (p *Proxy) clear(t *Target) {
	p.run++
	p.target, p.applied, p.calls, p.problems, p.served = t, false, nil, nil, 0
	p.counts = map[string]int{}
	p.open = map[net.Conn]struct{}{}
	p.keys = map[string]*session{}
}

// Reset closes the connections that are left and starts a new recording, in
// which the target fails.
func (p *Proxy) Reset(t *Target) {
	p.mu.Lock()
	for c := range p.open {
		c.Close()
	}
	p.clear(t)
	p.mu.Unlock()
	for range 200 { // let the old connections end, for at most two seconds
		p.mu.Lock()
		n := p.active
		p.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Recording is what happened since the last Reset.
type Recording struct {
	Calls    []Call
	Applied  bool // the target was reached
	Conns    int
	Problems []string
}

// Recording waits until the traffic stops and returns a copy.
func (p *Proxy) Recording() Recording {
	last := -1
	for range 25 {
		p.mu.Lock()
		n := len(p.calls)
		p.mu.Unlock()
		if n == last {
			break
		}
		last = n
		time.Sleep(20 * time.Millisecond)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	r := Recording{Applied: p.applied, Conns: p.served, Problems: append([]string(nil), p.problems...)}
	for _, c := range p.calls {
		r.Calls = append(r.Calls, *c)
	}
	return r
}

func (p *Proxy) problem(run int, format string, a ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := fmt.Sprintf(format, a...)
	if run != p.run || len(p.problems) > 20 {
		return
	}
	for _, old := range p.problems {
		if old == s {
			return
		}
	}
	p.problems = append(p.problems, s)
}

// track remembers a connection, or closes it if its run is over.
func (p *Proxy) track(run int, c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if run != p.run {
		c.Close()
		return false
	}
	p.open[c] = struct{}{}
	return true
}

func (p *Proxy) untrack(c net.Conn) {
	c.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.open, c)
}

func (p *Proxy) serve(client net.Conn) {
	p.mu.Lock()
	run := p.run
	p.active++
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.active--
		p.mu.Unlock()
	}()
	if !p.track(run, client) {
		return
	}
	defer p.untrack(client)
	cr := bufio.NewReaderSize(client, 64<<10)

	var startup []byte
	for {
		code, raw, err := pgwire.ReadStartup(cr)
		if err != nil {
			if err != io.EOF {
				p.problem(run, "a program connected that does not speak the Postgres protocol")
			}
			return
		}
		if code == pgwire.CodeSSL || code == pgwire.CodeGSS {
			// "N" means no encryption. A client that insists on it stops here.
			if _, err := client.Write([]byte("N")); err != nil {
				return
			}
			if _, err := cr.Peek(1); err != nil {
				p.problem(run, "a program insists on an encrypted connection; use sslmode=disable for the tests")
				return
			}
			continue
		}
		if code == pgwire.CodeCancel {
			p.cancel(raw)
			return
		}
		startup = raw
		break
	}

	server, err := p.upstream.dial()
	if err != nil {
		p.problem(run, "cannot reach the database: %v", err)
		client.Write(pgwire.Frame('E', pgwire.ErrorBody("FATAL", "08006", "failsweep cannot reach the database: "+err.Error())))
		return
	}
	if !p.track(run, server) {
		return
	}
	defer p.untrack(server)
	if _, err := server.Write(startup); err != nil {
		return
	}

	p.mu.Lock()
	p.nextConn++
	p.served++
	s := &session{p: p, run: run, id: p.nextConn, client: client, server: server,
		statements: map[string][]sqltext.Statement{}, portals: map[string][]sqltext.Statement{}}
	p.mu.Unlock()

	done := make(chan struct{}, 2)
	go func() { s.fromServer(bufio.NewReaderSize(server, 64<<10)); done <- struct{}{} }()
	go func() { s.fromClient(cr); done <- struct{}{} }()
	<-done
	client.Close()
	server.Close()
	<-done
}

// cancel passes on a request to stop a running statement.
func (p *Proxy) cancel(raw []byte) {
	p.mu.Lock()
	victim := p.keys[string(raw[8:])]
	p.mu.Unlock()
	if victim != nil && victim.cancelHang() {
		return
	}
	if up, err := p.upstream.dial(); err == nil {
		defer up.Close()
		up.SetDeadline(time.Now().Add(5 * time.Second))
		up.Write(raw)
		io.Copy(io.Discard, up)
	}
}
