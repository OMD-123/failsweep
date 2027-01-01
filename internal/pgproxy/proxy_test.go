package pgproxy

import (
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/OMD-123/failsweep/internal/fakepg"
)

func setup(t *testing.T, target *Target) (*fakepg.Server, *Proxy, *fakepg.Client) {
	t.Helper()
	f := fakepg.Start(t)
	p, err := Start("127.0.0.1:0", Address{"tcp", f.Addr()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	p.Reset(target)
	return f, p, fakepg.Connect(t, p.Addr())
}

func brief(calls []Call) string {
	var out []string
	for _, c := range calls {
		s := fmt.Sprintf("%s=%s%s", c.Kind, c.Tag, c.ErrCode)
		if c.InTx {
			s += " tx"
		}
		if !c.Delivered {
			s += " unheard"
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

const insert = "insert into a values (?)"

func TestPassesEverythingThrough(t *testing.T) {
	f, p, c := setup(t, nil)
	if got := c.Query("begin; insert into a values (1); commit"); got != "C C C Z" {
		t.Errorf("got %q", got)
	}
	c.Execute("insert into a values ($1)")
	c.Send('S', "")
	if got := c.Read(); got != "1 2 C Z" {
		t.Errorf("got %q", got)
	}
	if got := c.Query("select * from broken"); got != "E42P01 Z" {
		t.Errorf("got %q", got)
	}
	rec := p.Recording()
	want := "begin=BEGIN; write=INSERT 0 1 tx; commit=COMMIT tx; write=INSERT 0 1; read=42P01"
	if got := brief(rec.Calls); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
	if rec.Calls[3].Nth != 2 || rec.Calls[3].Batch == rec.Calls[0].Batch || rec.Conns != 1 {
		t.Errorf("got %+v", rec)
	}
	if f.Saved() != insert+","+insert {
		t.Errorf("saved %q", f.Saved())
	}
}

func TestDrop(t *testing.T) {
	f, p, c := setup(t, &Target{Shape: insert, Nth: 2, Fault: Drop})
	c.Query("insert into a values (1)")
	if got := c.Query("insert into a values (2)"); got != "closed" {
		t.Errorf("got %q", got)
	}
	if f.Saved() != insert || !p.Recording().Applied {
		t.Errorf("saved %q", f.Saved())
	}
	// A new connection works again: the failure happens once.
	if got := fakepg.Connect(t, p.Addr()).Query("insert into a values (3)"); got != "C Z" {
		t.Errorf("got %q", got)
	}
}

func TestLostReply(t *testing.T) {
	for name, act := range map[string]func(*fakepg.Client){
		"simple": func(c *fakepg.Client) { c.Send('Q', "insert into a values (1)\x00") },
		"sync":   func(c *fakepg.Client) { c.Execute("insert into a values (1)"); c.Send('S', "") },
		"flush":  func(c *fakepg.Client) { c.Execute("insert into a values (1)"); c.Send('H', "") }, // sends no Sync until it hears back
	} {
		t.Run(name, func(t *testing.T) {
			f, p, c := setup(t, &Target{Shape: insert, Nth: 1, Fault: LostReply})
			act(c)
			if got := c.Read(); strings.Contains(got, "C") || !strings.HasSuffix(got, "closed") {
				t.Errorf("got %q", got)
			}
			if got := brief(p.Recording().Calls); f.Saved() != insert || got != "write=INSERT 0 1 unheard" {
				t.Errorf("saved %q, calls %s", f.Saved(), got)
			}
		})
	}
}

// An earlier batch in the same flight must still get its answer.
func TestLostReplyAfterAnotherBatch(t *testing.T) {
	f, _, c := setup(t, &Target{Shape: insert, Nth: 1, Fault: LostReply})
	c.Execute("select b from a")
	c.Send('S', "")
	c.Execute("insert into a values (1)")
	c.Send('S', "")
	if got := c.Read(); got != "1 2 C Z" {
		t.Errorf("got %q", got)
	}
	if got := c.Read(); strings.Contains(got, "C") || !strings.HasSuffix(got, "closed") {
		t.Errorf("got %q", got)
	}
	if f.Saved() != insert {
		t.Errorf("saved %q", f.Saved())
	}
}

func TestError(t *testing.T) {
	f, p, c := setup(t, &Target{Shape: insert, Nth: 1, Fault: Error})
	c.Query("begin")
	c.Execute("insert into a values (1)")
	c.Send('S', "")
	if got := c.Read(); got != "1 2 E57014 Z" {
		t.Errorf("got %q", got)
	}
	c.Query("commit")
	if got := brief(p.Recording().Calls); got != "begin=BEGIN; write=57014 tx; commit=ROLLBACK tx" {
		t.Errorf("got %s", got)
	}
	if got := c.Query("insert into a values (2)"); got != "C Z" || f.Saved() != insert {
		t.Errorf("got %q, saved %q", got, f.Saved())
	}

	_, _, c = setup(t, &Target{Shape: insert, Nth: 1, Fault: Error})
	if got := c.Query("insert into a values (1)"); got != "E57014 Z" {
		t.Errorf("got %q", got)
	}
}

func TestHangAndCancel(t *testing.T) {
	f, p, c := setup(t, &Target{Shape: insert, Nth: 1, Fault: Hang})
	c.Send('Q', "insert into a values (1)\x00")
	c.Conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if got := c.Read(); got != "waiting" {
		t.Errorf("got %q", got)
	}
	c.Conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	k, err := net.Dial("tcp", p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	k.Write([]byte("\x00\x00\x00\x12\x04\xd2\x16\x2e\x00\x00\x00\x07secret"))
	io.Copy(io.Discard, k)
	k.Close()
	if got := c.Read(); got != "E57014 closed" || f.Saved() != "" {
		t.Errorf("got %q, saved %q", got, f.Saved())
	}
}

// While data is copied in, Postgres skips a Sync that it already has.
func TestCopyIn(t *testing.T) {
	s := &session{p: &Proxy{}, queue: []pending{{call: &Call{Shape: "copy"}}, {}}}
	s.note('G', nil)
	s.enqueue(nil, true, false)
	s.enqueue([]*Call{{Shape: "next"}}, true, false)
	s.note('C', []byte("COPY 2\x00"))
	s.note('Z', []byte("I"))
	if len(s.queue) != 2 || s.queue[0].call == nil || s.queue[0].call.Shape != "next" {
		t.Errorf("got %+v", s.queue)
	}
}

func TestResetForgetsOldConnections(t *testing.T) {
	_, p, c := setup(t, nil)
	c.Query("insert into a values (1)")
	p.Reset(nil)
	if got := c.Query("insert into a values (2)"); got != "closed" {
		t.Errorf("got %q", got)
	}
	if rec := p.Recording(); len(rec.Calls) != 0 || rec.Conns != 0 {
		t.Errorf("got %+v", rec)
	}
}

func TestBadInput(t *testing.T) {
	_, p, _ := setup(t, nil)
	for _, in := range []string{"GET / HTTP/1.1\r\n\r\n", "\x00\x00\x00\x00\x00\x00\x00\x00", "\xff\xff\xff\xff\x00\x03\x00\x00", "\x00"} {
		c, err := net.Dial("tcp", p.Addr())
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(5 * time.Second))
		c.Write([]byte(in))
		c.(*net.TCPConn).CloseWrite()
		if b, _ := io.ReadAll(c); len(b) != 0 {
			t.Errorf("%q: got %q", in, b)
		}
		c.Close()
	}
	// Broken messages after the login end that connection and nothing else.
	for _, in := range []string{"Q\x00\x00\x00\x00", "E\x00\x00\x00\x04", "P\x00\x00\x00\x05x", "B\x00\x00\x00\x06\x00x", "Q\x7f\xff\xff\xffhi"} {
		c := fakepg.Connect(t, p.Addr())
		c.Conn.Write([]byte(in))
		c.Conn.(*net.TCPConn).CloseWrite()
		io.Copy(io.Discard, c.Conn)
	}
	if got := fakepg.Connect(t, p.Addr()).Query("insert into a values (1)"); got != "C Z" {
		t.Errorf("got %q", got)
	}
}

func TestDatabaseAway(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	gone := ln.Addr().String()
	ln.Close()
	p, err := Start("127.0.0.1:0", Address{"tcp", gone})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, _ := net.Dial("tcp", p.Addr())
	defer c.Close()
	c.Write([]byte("\x00\x00\x00\x09\x00\x03\x00\x00\x00"))
	if b, _ := io.ReadAll(c); !strings.Contains(string(b), "cannot reach the database") {
		t.Errorf("got %q", b)
	}
	if got := p.Recording().Problems; len(got) != 1 {
		t.Errorf("got %q", got)
	}
}

func TestOnlyThisComputer(t *testing.T) {
	for _, a := range []string{"0.0.0.0:0", ":0", "example.com:0", "x"} {
		if p, err := Start(a, Address{}); err == nil {
			p.Close()
			t.Errorf("%s was allowed", a)
		}
	}
}

func TestRetryableErrors(t *testing.T) {
	for _, code := range []string{"40001", "40P01"} {
		_, p, c := setup(t, &Target{Shape: insert, Nth: 1, Fault: Error, SQLState: code})
		if got := c.Query("insert into a values (1)"); got != "E"+code+" Z" {
			t.Errorf("got %q for %s", got, code)
		}
		if got := p.Recording().Calls[0].ErrCode; got != code {
			t.Errorf("recorded %q, want %q", got, code)
		}
	}
}

func TestRetryableErrorLaterInBatch(t *testing.T) {
	_, p, c := setup(t, &Target{Shape: insert, Nth: 1, Fault: Error, SQLState: "40P01"})
	if got := c.Query("select 1; insert into a values (1); select 2"); got != "E40P01 Z" {
		t.Fatal(got)
	}
	calls := p.Recording().Calls
	if len(calls) != 3 || calls[0].Delivered || calls[0].ErrCode != "" || calls[1].Injected != Error || calls[1].ErrCode != "40P01" || !calls[1].Delivered || calls[2].Delivered {
		t.Fatalf("unexpected recording: %+v", calls)
	}
}
