// Package ipc is the framed request/response protocol between the service (Session 0) and the
// helper process in the user's session. It runs over inherited anonymous pipes: there is no
// network port and no shared secret. A frame is
//
//	[uint32 BE headerLen][uint32 BE dataLen][header JSON][data bytes]
package ipc

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"vdsbridge/internal/proto"
)

const (
	maxHeader = 32 << 20
	maxData   = 256 << 20
)

type wireErr struct {
	Status int    `json:"status"`
	Msg    string `json:"msg"`
}

type header struct {
	ID     uint64              `json:"id,omitempty"`
	Op     string              `json:"op,omitempty"`
	Args   json.RawMessage     `json:"args,omitempty"`
	Cancel bool                `json:"cancel,omitempty"`
	Result json.RawMessage     `json:"result,omitempty"`
	Err    *wireErr            `json:"err,omitempty"`
	Hello  *proto.HelperStatus `json:"hello,omitempty"`
}

func writeFrame(w io.Writer, h header, data []byte) error {
	hb, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if len(hb) > maxHeader || len(data) > maxData {
		return fmt.Errorf("ipc: çerçeve çok büyük (%d+%d bayt)", len(hb), len(data))
	}
	buf := make([]byte, 8, 8+len(hb))
	binary.BigEndian.PutUint32(buf[0:], uint32(len(hb)))
	binary.BigEndian.PutUint32(buf[4:], uint32(len(data)))
	buf = append(buf, hb...)
	// two writes instead of copying a whole screenshot; the caller's lock keeps the frame contiguous
	if _, err = w.Write(buf); err == nil && len(data) > 0 {
		_, err = w.Write(data)
	}
	return err
}

func readFrame(r io.Reader) (header, []byte, error) {
	var h header
	var pre [8]byte
	if _, err := io.ReadFull(r, pre[:]); err != nil {
		return h, nil, err
	}
	hl, dl := binary.BigEndian.Uint32(pre[0:]), binary.BigEndian.Uint32(pre[4:])
	if hl > maxHeader || dl > maxData {
		return h, nil, fmt.Errorf("ipc: geçersiz çerçeve boyutu (%d,%d)", hl, dl)
	}
	hb := make([]byte, hl)
	if _, err := io.ReadFull(r, hb); err != nil {
		return h, nil, err
	}
	if err := json.Unmarshal(hb, &h); err != nil {
		return h, nil, fmt.Errorf("ipc: başlık çözülemedi: %w", err)
	}
	var data []byte
	if dl > 0 {
		data = make([]byte, dl)
		if _, err := io.ReadFull(r, data); err != nil {
			return h, nil, err
		}
	}
	return h, data, nil
}

// Handler executes one operation on the helper side.
type Handler func(ctx context.Context, op string, args json.RawMessage, data []byte) (json.RawMessage, []byte, error)

// Serve answers requests from r on w until r is closed (EOF) or ctx ends. It first announces
// hello. Requests run concurrently; a cancel frame cancels the matching request's context.
func Serve(ctx context.Context, r io.Reader, w io.Writer, h Handler, hello proto.HelperStatus) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	var wmu sync.Mutex
	send := func(hd header, data []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return writeFrame(w, hd, data)
	}
	if err := send(header{Hello: &hello}, nil); err != nil {
		return err
	}

	var mu sync.Mutex
	cancels := map[uint64]context.CancelFunc{}
	var wg sync.WaitGroup
	defer wg.Wait()

	// when the context ends (not just on EOF) unblock the reader by closing it if possible
	if c, ok := r.(io.Closer); ok {
		go func() { <-ctx.Done(); c.Close() }()
	}

	for {
		hd, data, err := readFrame(r)
		if err != nil {
			stop()
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || ctx.Err() != nil {
				return nil
			}
			return err
		}
		if hd.Cancel {
			mu.Lock()
			if c := cancels[hd.ID]; c != nil {
				c()
			}
			mu.Unlock()
			continue
		}
		rctx, rcancel := context.WithCancel(ctx)
		mu.Lock()
		cancels[hd.ID] = rcancel
		mu.Unlock()
		wg.Add(1)
		go func(hd header, data []byte) {
			defer wg.Done()
			defer func() {
				mu.Lock()
				delete(cancels, hd.ID)
				mu.Unlock()
				rcancel()
			}()
			resp := header{ID: hd.ID}
			var out []byte
			func() {
				defer func() {
					if p := recover(); p != nil {
						resp.Err = &wireErr{Status: http.StatusInternalServerError, Msg: fmt.Sprintf("helper çöktü (%s): %v", hd.Op, p)}
					}
				}()
				res, o, err := h(rctx, hd.Op, hd.Args, data)
				if err != nil {
					var oe *proto.OpError
					if errors.As(err, &oe) {
						resp.Err = &wireErr{Status: oe.Status, Msg: oe.Msg}
					} else {
						resp.Err = &wireErr{Status: http.StatusInternalServerError, Msg: err.Error()}
					}
					return
				}
				resp.Result, out = res, o
			}()
			if err := send(resp, out); err != nil {
				stop()
			}
		}(hd, data)
	}
}

type reply struct {
	res  json.RawMessage
	data []byte
	err  error
}

// Conn is the service-side client of a helper.
type Conn struct {
	w   io.Writer
	wmu sync.Mutex

	mu      sync.Mutex
	next    uint64
	pending map[uint64]chan reply
	closed  error

	hello   proto.HelperStatus
	helloCh chan struct{}
	done    chan struct{}
	closer  io.Closer
}

// NewConn starts reading replies from r. closer (optional) is closed by Close.
func NewConn(r io.Reader, w io.Writer, closer io.Closer) *Conn {
	c := &Conn{w: w, pending: map[uint64]chan reply{}, helloCh: make(chan struct{}), done: make(chan struct{}), closer: closer}
	go c.readLoop(r)
	return c
}

func (c *Conn) readLoop(r io.Reader) {
	var helloOnce sync.Once
	for {
		hd, data, err := readFrame(r)
		if err != nil {
			c.fail(&proto.OpError{Status: http.StatusServiceUnavailable, Msg: "oturum yardımcısı ile bağlantı koptu"})
			return
		}
		if hd.Hello != nil {
			helloOnce.Do(func() {
				c.mu.Lock()
				c.hello = *hd.Hello
				c.mu.Unlock()
				close(c.helloCh)
			})
			continue
		}
		c.mu.Lock()
		ch := c.pending[hd.ID]
		delete(c.pending, hd.ID)
		c.mu.Unlock()
		if ch == nil {
			continue
		}
		rep := reply{res: hd.Result, data: data}
		if hd.Err != nil {
			rep.err = &proto.OpError{Status: hd.Err.Status, Msg: hd.Err.Msg}
		}
		ch <- rep
	}
}

func (c *Conn) fail(err error) {
	c.mu.Lock()
	if c.closed != nil {
		c.mu.Unlock()
		return
	}
	c.closed = err
	pend := c.pending
	c.pending = map[uint64]chan reply{}
	c.mu.Unlock()
	close(c.done)
	for _, ch := range pend {
		ch <- reply{err: err}
	}
}

// Done is closed when the helper connection is gone.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Hello waits for the helper's announcement.
func (c *Conn) Hello(timeout time.Duration) (proto.HelperStatus, error) {
	select {
	case <-c.helloCh:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.hello, nil
	case <-c.done:
		return proto.HelperStatus{}, &proto.OpError{Status: http.StatusServiceUnavailable, Msg: "oturum yardımcısı başlarken kapandı"}
	case <-time.After(timeout):
		return proto.HelperStatus{}, &proto.OpError{Status: http.StatusServiceUnavailable, Msg: "oturum yardımcısı zamanında hazır olmadı"}
	}
}

// Close drops the connection (the helper exits when its stdin ends).
func (c *Conn) Close() {
	c.fail(&proto.OpError{Status: http.StatusServiceUnavailable, Msg: "oturum yardımcısı kapatıldı"})
	if c.closer != nil {
		c.closer.Close()
	}
}

// Call performs one operation on the helper.
func (c *Conn) Call(ctx context.Context, op string, args any, data []byte) (json.RawMessage, []byte, error) {
	var raw json.RawMessage
	switch a := args.(type) {
	case nil:
	case json.RawMessage:
		raw = a
	default:
		b, err := json.Marshal(a)
		if err != nil {
			return nil, nil, err
		}
		raw = b
	}
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.closed != nil {
		err := c.closed
		c.mu.Unlock()
		return nil, nil, err
	}
	c.next++
	id := c.next
	c.pending[id] = ch
	c.mu.Unlock()

	c.wmu.Lock()
	err := writeFrame(c.w, header{ID: id, Op: op, Args: raw}, data)
	c.wmu.Unlock()
	if err != nil {
		ferr := &proto.OpError{Status: http.StatusServiceUnavailable, Msg: "oturum yardımcısına yazılamadı: " + err.Error()}
		c.fail(ferr)
		return nil, nil, ferr
	}
	select {
	case rep := <-ch:
		return rep.res, rep.data, rep.err
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		c.wmu.Lock()
		_ = writeFrame(c.w, header{ID: id, Cancel: true}, nil)
		c.wmu.Unlock()
		return nil, nil, ctx.Err()
	}
}
