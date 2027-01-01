package pgproxy

import (
	"bufio"
	"io"
	"net"
	"sync"
	"time"

	"github.com/OMD-123/failsweep/internal/pgwire"
	"github.com/OMD-123/failsweep/internal/sqltext"
)

// A statement that cannot work, used to make the database itself fail. That
// ends an open transaction exactly as a real error would.
const (
	badPortal     = "failsweep_no_such_portal"
	badPortalCode = "34000"
	badQuery      = "SELECT failsweep_no_such_function()"
	badQueryCode  = "42883"
)

// pending is something that the client asked for and the server has not
// finished yet.
type pending struct {
	call  *Call // nil for the end of a batch
	query bool  // the end of a simple query, which always gets an answer
}

// session is one connection.
type session struct {
	p              *Proxy
	run, id        int
	client, server net.Conn

	// Used only by fromClient.
	statements map[string][]sqltext.Statement
	portals    map[string][]sqltext.Statement
	batch      int

	mu       sync.Mutex
	inTx     bool
	queue    []pending
	lost     *Call  // lost reply: from this call on, the client hears nothing
	hung     bool   // hang: the client is left waiting
	sqlState string // SQLSTATE requested for the injected failure
	rewrite  string // error: replace the error with this code
}

// begin records statements that the client sends together, and says whether
// one of them should fail.
func (s *session) begin(sts []sqltext.Statement) ([]*Call, Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if s.run != p.run {
		return nil, Drop // left over from an earlier run
	}
	var calls []*Call
	fault := None
	for _, st := range sts {
		p.counts[st.Shape]++
		c := &Call{Conn: s.id, Batch: s.batch, Shape: st.Shape, Kind: st.Kind, Name: st.Name, Nth: p.counts[st.Shape], InTx: s.inTx}
		switch st.Kind {
		case sqltext.Begin:
			s.inTx = true
		case sqltext.Commit, sqltext.Rollback:
			s.inTx = false
		}
		if t := p.target; t != nil && !p.applied && t.Shape == c.Shape && t.Nth == c.Nth {
			p.applied = true
			c.Injected = t.Fault
			fault = t.Fault
			s.sqlState = t.SQLState
		}
		p.calls = append(p.calls, c)
		calls = append(calls, c)
	}
	return calls, fault
}

func (s *session) enqueue(calls []*Call, end, query bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range calls {
		if c.Injected == LostReply {
			s.lost = c
		}
	}
	for _, c := range calls {
		s.queue = append(s.queue, pending{call: c})
	}
	if end {
		s.queue = append(s.queue, pending{query: query})
	}
}

func (s *session) fromClient(r *bufio.Reader) {
	// Small messages travel together, but none waits for a later one.
	w := bufio.NewWriterSize(s.server, 32<<10)
	flush := func() bool { return r.Buffered() > 0 || w.Flush() == nil }
	for {
		typ, size, err := pgwire.ReadHead(r)
		if err != nil {
			return
		}
		switch typ {
		case 'P', 'B', 'C', 'E', 'Q', 'S':
		default:
			if pgwire.PassBody(w, r, typ, size) != nil || !flush() {
				return
			}
			continue
		}
		body, err := pgwire.ReadBody(r, size)
		if err != nil {
			return
		}
		out := pgwire.Frame(typ, body)
		var calls []*Call
		fault := None
		switch typ {
		case 'P': // Parse: give a statement a name
			if name, rest, ok := pgwire.Text(body); ok {
				if sql, _, ok := pgwire.Text(rest); ok {
					s.statements[name] = sqltext.Parse(sql)
				}
			}
		case 'B': // Bind: give the statement its values
			if portal, rest, ok := pgwire.Text(body); ok {
				if name, _, ok := pgwire.Text(rest); ok {
					s.portals[portal] = s.statements[name]
				}
			}
		case 'C': // Close
			if len(body) > 1 {
				if name, _, ok := pgwire.Text(body[1:]); ok && body[0] == 'S' {
					delete(s.statements, name)
				} else if ok {
					delete(s.portals, name)
				}
			}
		case 'E': // Execute
			portal, _, _ := pgwire.Text(body)
			if calls, fault = s.begin(s.portals[portal]); fault == Error {
				out = pgwire.Frame('E', append([]byte(badPortal+"\x00"), 0, 0, 0, 0))
				s.failWith(badPortalCode)
			}
		case 'Q': // Query: text with the values inside
			sql, _, _ := pgwire.Text(body)
			if calls, fault = s.begin(sqltext.Parse(sql)); fault == Error {
				// The replacement query produces one error and no other replies.
				// Keep the whole batch in the recording, but queue only its target.
				for _, c := range calls {
					if c.Injected == Error {
						calls = []*Call{c}
						break
					}
				}
				out = pgwire.Frame('Q', []byte(badQuery+"\x00"))
				s.failWith(badQueryCode)
			}
		}

		switch fault {
		case Drop:
			return
		case Hang:
			w.Flush()
			s.mu.Lock()
			s.hung = true
			s.mu.Unlock()
			io.Copy(io.Discard, r) // until the program gives up
			return
		}
		end := typ == 'Q' || typ == 'S'
		if calls != nil || end {
			s.enqueue(calls, end, typ == 'Q')
		}
		if end {
			s.batch++
		}
		if _, err := w.Write(out); err != nil || !flush() {
			return
		}
		if fault == LostReply && typ == 'E' {
			// Outside a transaction the work is saved only at the next Sync. A
			// client that first waits for an answer would never send one.
			time.AfterFunc(300*time.Millisecond, func() { s.server.Write(pgwire.Frame('S', nil)) })
		}
	}
}

// quiet is true once the lost call is the one being answered, or is done.
// Answers to earlier calls still get through. It needs the lock.
func (s *session) quiet() bool {
	if s.lost == nil {
		return false
	}
	for i, q := range s.queue {
		if q.call == s.lost {
			return i == 0
		}
	}
	return true
}

func (s *session) failWith(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rewrite = code
}

func (s *session) fromServer(r *bufio.Reader) {
	w := bufio.NewWriterSize(s.client, 32<<10)
	for {
		typ, size, err := pgwire.ReadHead(r)
		if err != nil {
			return
		}
		s.mu.Lock()
		quiet := s.quiet()
		s.mu.Unlock()
		switch typ {
		case 'C', 'I', 's', 'E', 'K', 'Z', 'G':
			body, err := pgwire.ReadBody(r, size)
			if err != nil {
				return
			}
			out, last := s.note(typ, body)
			if quiet || last {
				if w.Flush() != nil || last {
					return // the work is done and the program never hears about it
				}
				continue
			}
			if _, err := w.Write(out); err != nil {
				return
			}
		default: // rows and everything else
			if quiet {
				if _, err := io.CopyN(io.Discard, r, size); err != nil {
					return
				}
				continue
			}
			if pgwire.PassBody(w, r, typ, size) != nil {
				return
			}
		}
		if r.Buffered() == 0 && w.Flush() != nil {
			return
		}
	}
}

// note keeps track of what the server finished. It returns the message to pass
// on, and whether the connection should end here.
func (s *session) note(typ byte, body []byte) (out []byte, last bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	quiet := s.quiet()
	out = pgwire.Frame(typ, body)
	finish := func(tag, code string) {
		if len(s.queue) == 0 || s.queue[0].call == nil {
			return
		}
		c := s.queue[0].call
		s.p.mu.Lock()
		c.Tag, c.ErrCode, c.Delivered = tag, code, !quiet
		s.p.mu.Unlock()
		s.queue = s.queue[1:]
	}
	switch typ {
	case 'C': // finished
		tag, _, _ := pgwire.Text(body)
		finish(tag, "")
	case 'I', 's': // nothing to do, or stopped at a row limit
		finish("", "")
	case 'E':
		code := pgwire.ErrorCode(body)
		if s.rewrite != "" && code == s.rewrite {
			code = s.sqlState
			if code == "" || ErrorMessage(code) == "" {
				code = ErrorCode
			}
			out = pgwire.Frame('E', pgwire.ErrorBody("ERROR", code, ErrorMessage(code)))
			s.rewrite = ""
		}
		finish("", code)
	case 'K': // the key that cancels this connection
		s.p.mu.Lock()
		if s.run == s.p.run {
			s.p.keys[string(body)] = s
		}
		s.p.mu.Unlock()
	case 'G':
		// While data is copied in, the server ignores every Sync it already has.
		keep := s.queue[:0]
		for _, q := range s.queue {
			if q.call != nil || q.query {
				keep = append(keep, q)
			}
		}
		s.queue = keep
	case 'Z': // the batch is over
		for i, q := range s.queue {
			if q.call == nil {
				s.queue = s.queue[i+1:]
				break
			}
		}
		if len(s.queue) == 0 && len(body) == 1 {
			s.inTx, s.rewrite = body[0] != 'I', ""
		}
		return out, quiet && s.quiet()
	}
	return out, false
}

// cancelHang answers a call that was left hanging the way Postgres answers a
// cancelled one. It returns false if nothing hangs here.
func (s *session) cancelHang() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hung {
		return false
	}
	s.client.Write(pgwire.Frame('E', pgwire.ErrorBody("ERROR", ErrorCode, "canceling statement due to user request (failsweep)")))
	s.client.Close()
	return true
}
