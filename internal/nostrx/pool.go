package nostrx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	fnostr "fiatjaf.com/nostr"
	"github.com/coder/websocket"
)

const (
	defaultRelayConnIdleTimeout = 45 * time.Second
	relayCloseWriteTimeout      = 500 * time.Millisecond
)

type relaySubMsg struct {
	kind   string
	raw    json.RawMessage
	reason string
	err    error
}

type relaySub struct {
	id   string
	ch   chan relaySubMsg
	done chan struct{}
	once sync.Once
}

func (s *relaySub) closeDone() {
	s.once.Do(func() { close(s.done) })
}

type dialCall struct {
	done   chan struct{}
	cancel context.CancelFunc
	rc     *relayConn
	err    error
}

// relayConnPool maintains one persistent multiplexed WebSocket connection per
// relay URL so consecutive and concurrent Nostr REQ queries reuse TCP+TLS+WS
// sessions instead of dialing fresh sockets per query.
type relayConnPool struct {
	mu          sync.Mutex
	conns       map[string]*relayConn
	dialing     map[string]*dialCall
	closed      bool
	idleTimeout time.Duration
}

func newRelayConnPool() *relayConnPool {
	return &relayConnPool{
		conns:       make(map[string]*relayConn),
		dialing:     make(map[string]*dialCall),
		idleTimeout: defaultRelayConnIdleTimeout,
	}
}

func (p *relayConnPool) close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	for _, call := range p.dialing {
		call.cancel()
	}
	conns := make([]*relayConn, 0, len(p.conns))
	for url, rc := range p.conns {
		conns = append(conns, rc)
		delete(p.conns, url)
	}
	p.mu.Unlock()
	for _, rc := range conns {
		rc.closeWithErr(errors.New("relay pool closed"))
	}
}

func (p *relayConnPool) getOrDial(ctx context.Context, relayURL string) (*relayConn, bool, error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, false, errors.New("relay pool closed")
		}
		if rc := p.conns[relayURL]; rc != nil && !rc.isClosed() {
			p.mu.Unlock()
			return rc, true, nil
		}
		if call := p.dialing[relayURL]; call != nil {
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, false, ctx.Err()
			case <-call.done:
				if call.err != nil {
					// A canceled leader should not cancel other callers.
					if ctx.Err() == nil && (errors.Is(call.err, context.Canceled) || errors.Is(call.err, context.DeadlineExceeded)) {
						continue
					}
					return nil, false, call.err
				}
				if call.rc != nil && !call.rc.isClosed() {
					return call.rc, true, nil
				}
				continue
			}
		}
		dialCtx, cancel := context.WithCancel(ctx)
		call := &dialCall{done: make(chan struct{}), cancel: cancel}
		p.dialing[relayURL] = call
		p.mu.Unlock()

		rc, err := p.dial(dialCtx, relayURL)
		cancel()
		p.mu.Lock()
		delete(p.dialing, relayURL)
		if p.closed {
			err = errors.New("relay pool closed")
		}
		if err == nil {
			p.conns[relayURL] = rc
			call.rc = rc
		} else {
			call.err = err
		}
		close(call.done)
		p.mu.Unlock()
		// Closing evicts the socket and therefore acquires p.mu.
		if err != nil && rc != nil {
			rc.closeWithErr(err)
			return nil, false, err
		}
		return rc, false, err
	}
}

func (p *relayConnPool) dial(ctx context.Context, relayURL string) (*relayConn, error) {
	ws, _, err := websocket.Dial(ctx, relayURL, defaultRelayDialOptions())
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(4 << 20)
	readCtx, cancel := context.WithCancel(context.Background())
	rc := &relayConn{
		url:    relayURL,
		pool:   p,
		ws:     ws,
		cancel: cancel,
		subs:   make(map[string]*relaySub),
	}
	go rc.readLoop(readCtx)
	return rc, nil
}

func (p *relayConnPool) evict(relayURL string, rc *relayConn) {
	if p == nil || rc == nil {
		return
	}
	p.mu.Lock()
	if p.conns[relayURL] == rc {
		delete(p.conns, relayURL)
	}
	p.mu.Unlock()
}

type relayConn struct {
	url     string
	pool    *relayConnPool
	ws      *websocket.Conn
	cancel  context.CancelFunc
	writeMu sync.Mutex

	mu        sync.Mutex
	subs      map[string]*relaySub
	totalSubs int
	idleTimer *time.Timer
	closed    bool
	closeErr  error
}

func (rc *relayConn) wasShared() bool {
	rc.mu.Lock()
	shared := rc.totalSubs > 1
	rc.mu.Unlock()
	return shared
}

func (rc *relayConn) isClosed() bool {
	rc.mu.Lock()
	closed := rc.closed
	rc.mu.Unlock()
	return closed
}

func (rc *relayConn) register(subID string, bufSize int) (*relaySub, error) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.closed {
		if rc.closeErr != nil {
			return nil, rc.closeErr
		}
		return nil, io.EOF
	}
	if rc.idleTimer != nil {
		rc.idleTimer.Stop()
		rc.idleTimer = nil
	}
	sub := &relaySub{
		id:   subID,
		ch:   make(chan relaySubMsg, bufSize),
		done: make(chan struct{}),
	}
	rc.subs[subID] = sub
	rc.totalSubs++
	return sub, nil
}

func (rc *relayConn) unregister(subID string) {
	rc.mu.Lock()
	if sub, ok := rc.subs[subID]; ok {
		delete(rc.subs, subID)
		sub.closeDone()
	}
	if !rc.closed && len(rc.subs) == 0 && rc.pool != nil && rc.pool.idleTimeout > 0 {
		timeout := rc.pool.idleTimeout
		if rc.idleTimer != nil {
			rc.idleTimer.Stop()
		}
		generation := rc.totalSubs
		rc.idleTimer = time.AfterFunc(timeout, func() {
			rc.shutdown(errors.New("relay connection idle timeout"), generation)
		})
	}
	rc.mu.Unlock()
}

func (rc *relayConn) writeText(ctx context.Context, payload []byte) error {
	rc.writeMu.Lock()
	defer rc.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Canceling a WebSocket write closes the whole socket. Once a frame is
	// in flight, keep its deadline but isolate it from navigation cancels.
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(context.WithoutCancel(ctx), deadline)
		defer cancel()
	}
	err := rc.ws.Write(ctx, websocket.MessageText, payload)
	if err != nil {
		rc.closeWithErr(err)
	}
	return err
}

func (rc *relayConn) closeWithErr(err error) {
	rc.shutdown(err, 0)
}

// A stopped idle timer may already be running. Check its generation and mark
// the connection closed under the same lock used by register.
func (rc *relayConn) shutdown(err error, idleGeneration int) {
	if err == nil {
		err = io.EOF
	}
	rc.mu.Lock()
	if rc.closed || (idleGeneration != 0 && (len(rc.subs) > 0 || idleGeneration != rc.totalSubs)) {
		rc.mu.Unlock()
		return
	}
	rc.closed = true
	rc.closeErr = err
	if rc.idleTimer != nil {
		rc.idleTimer.Stop()
		rc.idleTimer = nil
	}
	subs := make([]*relaySub, 0, len(rc.subs))
	for id, sub := range rc.subs {
		subs = append(subs, sub)
		delete(rc.subs, id)
	}
	rc.mu.Unlock()

	if rc.pool != nil {
		rc.pool.evict(rc.url, rc)
	}
	rc.cancel()
	for _, sub := range subs {
		select {
		case sub.ch <- relaySubMsg{kind: "ERR", err: err}:
		default:
		}
		sub.closeDone()
	}
	_ = rc.ws.CloseNow()
}

func (rc *relayConn) dispatch(subID string, msg relaySubMsg) {
	rc.mu.Lock()
	sub := rc.subs[subID]
	rc.mu.Unlock()
	if sub == nil {
		return
	}
	select {
	case sub.ch <- msg:
	case <-sub.done:
	}
}

func (rc *relayConn) readLoop(ctx context.Context) {
	for {
		msgType, msg, err := rc.ws.Read(ctx)
		if err != nil {
			rc.closeWithErr(err)
			return
		}
		if msgType != websocket.MessageText {
			continue
		}
		var envelope []json.RawMessage
		if err := json.Unmarshal(msg, &envelope); err != nil || len(envelope) < 2 {
			continue
		}
		var typ string
		if err := json.Unmarshal(envelope[0], &typ); err != nil {
			continue
		}
		switch typ {
		case "EOSE":
			var subID string
			if json.Unmarshal(envelope[1], &subID) == nil && subID != "" {
				rc.dispatch(subID, relaySubMsg{kind: "EOSE"})
			}
		case "CLOSED":
			var subID string
			if json.Unmarshal(envelope[1], &subID) != nil || subID == "" {
				continue
			}
			reason := ""
			if len(envelope) >= 3 {
				_ = json.Unmarshal(envelope[2], &reason)
			}
			rc.dispatch(subID, relaySubMsg{kind: "CLOSED", reason: reason})
		case "NOTICE":
			var notice string
			_ = json.Unmarshal(envelope[1], &notice)
			slog.Debug("relay NOTICE", "relay", rc.url, "notice", notice)
		case "AUTH":
			slog.Info("relay AUTH challenge - skipping (anonymous client)", "relay", rc.url)
			rc.closeWithErr(&relayPolicyError{kind: relayPolicyKindAuth, reason: "nip42 challenge"})
			return
		case "EVENT":
			var subID string
			if json.Unmarshal(envelope[1], &subID) != nil || subID == "" {
				continue
			}
			var raw json.RawMessage
			if len(envelope) >= 3 {
				raw = envelope[2] // Unmarshal already copied this RawMessage.
			}
			rc.dispatch(subID, relaySubMsg{kind: "EVENT", raw: raw})
		}
	}
}

func (c *Client) connPool() *relayConnPool {
	c.outboundMu.Lock()
	defer c.outboundMu.Unlock()
	if c.pool == nil {
		c.pool = newRelayConnPool()
	}
	return c.pool
}

func (c *Client) fetchRelayRaw(ctx context.Context, relayURL string, filter fnostr.Filter, limit int, strict bool) ([]fnostr.Event, error) {
	if err := c.acquireOutbound(ctx); err != nil {
		return nil, err
	}
	defer c.releaseOutbound()

	pool := c.connPool()
	reqSubID := "ptxt-" + randomHex(8)
	reqPayload, err := json.Marshal([]any{"REQ", reqSubID, filter})
	if err != nil {
		return nil, err
	}
	bufSize := min(max(limit+4, 32), 256)

	for attempt := range 2 {
		rc, reused, err := pool.getOrDial(ctx, relayURL)
		if err != nil {
			return nil, err
		}
		sub, err := rc.register(reqSubID, bufSize)
		if err != nil {
			rc.closeWithErr(err)
			if reused && attempt == 0 {
				continue
			}
			return nil, err
		}
		if err := rc.writeText(ctx, reqPayload); err != nil {
			rc.unregister(reqSubID)
			if reused && attempt == 0 && ctx.Err() == nil {
				continue
			}
			return nil, err
		}

		rawEvents, retry, fetchErr := c.readRelaySub(ctx, relayURL, rc, sub, limit, strict, attempt == 0, reused)
		rc.unregister(reqSubID)
		if retry {
			rc.closeWithErr(fetchErr)
			continue
		}
		// Send CLOSE so the relay frees our subscription while the underlying
		// WebSocket remains open in the pool for subsequent queries.
		if !rc.isClosed() {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), relayCloseWriteTimeout)
			_ = rc.writeText(closeCtx, []byte(fmt.Sprintf(`["CLOSE","%s"]`, reqSubID)))
			closeCancel()
		}
		return rawEvents, fetchErr
	}
	return nil, io.EOF
}

func (c *Client) readRelaySub(ctx context.Context, relayURL string, rc *relayConn, sub *relaySub, limit int, strict bool, firstAttempt, reused bool) ([]fnostr.Event, bool, error) {
	var rawEvents []fnostr.Event
	gotFrame := false
	canRetryEmptyClose := func(err error) bool {
		var policy *relayPolicyError
		return firstAttempt && !gotFrame && ctx.Err() == nil && !errors.As(err, &policy) && (reused || rc.wasShared())
	}
	handleMsg := func(msg relaySubMsg) (done bool, retry bool, err error) {
		switch msg.kind {
		case "EOSE":
			return true, false, nil
		case "CLOSED":
			if msg.reason != "" {
				slog.Info("relay CLOSED", "relay", relayURL, "events", len(rawEvents), "reason", msg.reason)
				if kind, ok := classifyClosedPolicyReason(msg.reason); ok {
					return true, false, &relayPolicyError{kind: kind, reason: msg.reason}
				}
			}
			if strict {
				rawEvents = nil
				return true, false, errors.New("relay closed the subscription")
			}
			return true, false, nil
		case "ERR":
			if canRetryEmptyClose(msg.err) {
				return true, true, msg.err
			}
			if !strict && (errors.Is(msg.err, context.DeadlineExceeded) || errors.Is(msg.err, context.Canceled) || errors.Is(msg.err, io.EOF)) {
				return true, false, nil
			}
			return true, false, msg.err
		case "EVENT":
			gotFrame = true
			if len(msg.raw) == 0 {
				if strict {
					rawEvents = nil
					return true, false, errors.New("missing event")
				}
				return false, false, nil
			}
			var ev fnostr.Event
			if err := json.Unmarshal(msg.raw, &ev); err != nil {
				if strict {
					rawEvents = nil
					return true, false, err
				}
				return false, false, nil
			}
			rawEvents = append(rawEvents, ev)
		}
		return false, false, nil
	}

	for len(rawEvents) < limit {
		// Always prefer already-buffered frames over sub.done/ctx.Done so a fast
		// relay that sends EVENT+EOSE and immediately closes never loses frames.
		select {
		case msg := <-sub.ch:
			if done, retry, err := handleMsg(msg); done {
				return rawEvents, retry, err
			}
			continue
		default:
		}
		select {
		case <-ctx.Done():
			if !strict {
				return rawEvents, false, nil
			}
			return rawEvents, false, ctx.Err()
		case msg := <-sub.ch:
			if done, retry, err := handleMsg(msg); done {
				return rawEvents, retry, err
			}
		case <-sub.done:
			// Drain any frames queued before the connection closed.
			for len(rawEvents) < limit {
				select {
				case msg := <-sub.ch:
					if done, retry, err := handleMsg(msg); done {
						return rawEvents, retry, err
					}
				default:
					rc.mu.Lock()
					err := rc.closeErr
					rc.mu.Unlock()
					if err == nil {
						err = io.EOF
					}
					if canRetryEmptyClose(err) {
						return nil, true, err
					}
					if !strict && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF)) {
						return rawEvents, false, nil
					}
					return rawEvents, false, err
				}
			}
			return rawEvents, false, nil
		}
	}
	return rawEvents, false, nil
}
