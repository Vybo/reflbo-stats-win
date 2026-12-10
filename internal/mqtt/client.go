package mqtt

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// Message is a PUBLISH's topic and payload.
type Message struct {
	Topic   string
	Payload []byte
	Retain  bool // incoming: the broker sent a retained message on subscribing; outgoing: retain it
}

// Options says how to connect.
type Options struct {
	Addr      string // host:port
	ClientID  string
	Username  string        // "" sends neither a user name nor a password
	Password  string        // sent, with its flag, only when Username and Password are both non-empty
	KeepAlive time.Duration // 0: none
	Will      *Message      // QoS 1; the broker publishes it if the connection ends without Disconnect
}

// RefusedError is a CONNACK that refused the connection.
type RefusedError struct{ Code byte }

func (e *RefusedError) Error() string { return fmt.Sprintf("the broker refused (code %d)", e.Code) }

// Login says whether the broker refused the login: code 4 (bad user name or password) or 5 (not authorised).
func (e *RefusedError) Login() bool { return e.Code == 4 || e.Code == 5 }

// ErrClosed is the error of a connection that has ended.
var ErrClosed = errors.New("mqtt: closed")

// ErrSubscriptionRefused is a SUBACK that refused a filter (0x80), mostly a broker's ACL.
var ErrSubscriptionRefused = errors.New("mqtt: the broker refused a subscription")

const (
	maxIncoming  = 256 << 10 // bytes; Home Assistant's own configs are far smaller
	writeTimeout = 10 * time.Second
	dialTimeout  = 10 * time.Second
	inbox        = 64
)

var past = time.Unix(1, 0)

// Conn is one connection to a broker.
type Conn struct {
	nc        net.Conn
	r         *bufio.Reader
	keepAlive time.Duration

	wmu sync.Mutex // one writer at a time

	mu      sync.Mutex
	nextID  uint16
	pending map[uint16]chan []byte // a PUBACK (nil) or a SUBACK's return codes, by packet id

	msgs chan Message
	done chan struct{}
	once sync.Once
	err  error
}

// Dial connects and logs in. It returns as soon as ctx is done, at any stage (TCP, the CONNECT, the CONNACK);
// without a deadline in ctx it gives up after 10 s. A half-made connection is closed.
func Dial(ctx context.Context, o Options) (*Conn, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, dialTimeout)
		defer cancel()
	}
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", o.Addr)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	nc.SetDeadline(deadline)
	fired := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		nc.SetDeadline(past)
		close(fired)
	})
	r := bufio.NewReader(nc)
	code, err := handshake(nc, r, o)
	if !stop() {
		<-fired
		nc.Close()
		return nil, ctx.Err()
	}
	if err != nil {
		nc.Close()
		return nil, err
	}
	if code != 0 {
		nc.Close()
		return nil, &RefusedError{Code: code}
	}
	nc.SetDeadline(time.Time{})
	c := &Conn{nc: nc, r: r, keepAlive: o.KeepAlive, pending: map[uint16]chan []byte{},
		msgs: make(chan Message, inbox), done: make(chan struct{})}
	go c.read()
	if c.keepAlive > 0 {
		go c.ping()
	}
	return c, nil
}

// handshake sends the CONNECT and reads the CONNACK's return code.
func handshake(nc net.Conn, r *bufio.Reader, o Options) (byte, error) {
	if _, err := nc.Write(connectPacket(o)); err != nil {
		return 0, err
	}
	first, body, err := readPacket(r, maxIncoming)
	if err != nil {
		return 0, err
	}
	if first>>4 != typeConnack || len(body) != 2 {
		return 0, errors.New("mqtt: the broker didn't answer with a CONNACK")
	}
	return body[1], nil
}

// Publish sends m. At QoS 0 it returns once written; at QoS 1 once the broker acknowledged it. It also returns,
// with an error wrapping ErrClosed, as soon as the connection ends.
func (c *Conn) Publish(ctx context.Context, m Message, qos byte) error {
	if qos == 0 {
		return c.write(ctx, publishPacket(m, 0, 0))
	}
	id, ack, err := c.reserve()
	if err != nil {
		return err
	}
	defer c.release(id)
	if err := c.write(ctx, publishPacket(m, 1, id)); err != nil {
		return err
	}
	_, err = c.wait(ctx, ack)
	return err
}

// Subscribe asks for each filter at QoS 0 in one SUBSCRIBE and waits for the SUBACK. A refused filter is an
// error wrapping ErrSubscriptionRefused.
func (c *Conn) Subscribe(ctx context.Context, filters ...string) error {
	id, ack, err := c.reserve()
	if err != nil {
		return err
	}
	defer c.release(id)
	if err := c.write(ctx, subscribePacket(id, filters)); err != nil {
		return err
	}
	codes, err := c.wait(ctx, ack)
	if err != nil {
		return err
	}
	for i, code := range codes {
		if code == 0x80 && i < len(filters) {
			return fmt.Errorf("%w: %s", ErrSubscriptionRefused, filters[i])
		}
	}
	return nil
}

// Messages are the incoming PUBLISHes. Once 64 wait unread, more are dropped.
func (c *Conn) Messages() <-chan Message { return c.msgs }

// Done is closed when the connection has ended.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err says why the connection ended, once Done is closed.
func (c *Conn) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// Disconnect sends DISCONNECT, so the broker drops the will, and closes.
func (c *Conn) Disconnect() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c.write(ctx, []byte{typeDisconnect << 4, 0})
	c.end(ErrClosed)
}

// Close closes without DISCONNECT, so the broker publishes the will.
func (c *Conn) Close() { c.end(ErrClosed) }

func (c *Conn) end(err error) {
	c.once.Do(func() {
		c.err = err
		c.nc.Close()
		close(c.done)
	})
}

// closedErr is what a call gets once the connection has ended.
func (c *Conn) closedErr() error {
	if c.err == nil || errors.Is(c.err, ErrClosed) {
		return ErrClosed
	}
	return fmt.Errorf("%w: %v", ErrClosed, c.err)
}

// write sends one packet. Its deadline is ctx's (10 s without one), and ctx ending stops it. A write that
// fails leaves the stream unusable, so it ends the connection.
func (c *Conn) write(ctx context.Context, p []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	select {
	case <-c.done:
		return c.closedErr()
	default:
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(writeTimeout)
	}
	c.nc.SetWriteDeadline(deadline)
	fired := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		c.nc.SetWriteDeadline(past)
		close(fired)
	})
	_, err := c.nc.Write(p)
	if !stop() {
		<-fired
	}
	if err != nil {
		c.end(err)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return c.closedErr()
	}
	return nil
}

// reserve takes a free packet id (1-65535) and the channel its acknowledgement will come on.
func (c *Conn) reserve() (uint16, chan []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) >= 65535 {
		return 0, nil, errors.New("mqtt: no free packet id")
	}
	for {
		c.nextID++
		if c.nextID == 0 {
			continue
		}
		if _, used := c.pending[c.nextID]; !used {
			break
		}
	}
	ch := make(chan []byte, 1)
	c.pending[c.nextID] = ch
	return c.nextID, ch, nil
}

func (c *Conn) release(id uint16) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Conn) wait(ctx context.Context, ack chan []byte) ([]byte, error) {
	select {
	case codes := <-ack:
		return codes, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, c.closedErr()
	}
}

func (c *Conn) acked(id uint16, codes []byte) {
	c.mu.Lock()
	ch := c.pending[id]
	c.mu.Unlock()
	if ch != nil {
		select {
		case ch <- codes:
		default:
		}
	}
}

// read is the connection's one reader. With a keep-alive, a broker silent for 1.5 times it ends the connection.
func (c *Conn) read() {
	for {
		if c.keepAlive > 0 {
			c.nc.SetReadDeadline(time.Now().Add(c.keepAlive * 3 / 2))
		}
		first, body, err := readPacket(c.r, maxIncoming)
		if err != nil {
			c.end(err)
			return
		}
		switch first >> 4 {
		case typePublish:
			m, qos, id, err := parsePublish(first, body)
			if err != nil {
				c.end(err)
				return
			}
			if qos == 1 {
				go c.write(context.Background(), ackPacket(typePuback, id))
			}
			select {
			case c.msgs <- m:
			default: // nobody is reading: drop it rather than stall the acknowledgements
			}
		case typePuback:
			if len(body) >= 2 {
				c.acked(binary.BigEndian.Uint16(body), nil)
			}
		case typeSuback:
			if len(body) >= 2 {
				c.acked(binary.BigEndian.Uint16(body), append([]byte(nil), body[2:]...))
			}
		}
	}
}

// ping sends a PINGREQ every half keep-alive.
func (c *Conn) ping() {
	t := time.NewTicker(c.keepAlive / 2)
	defer t.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-t.C:
			c.write(context.Background(), []byte{typePingreq << 4, 0})
		}
	}
}

// Backoff gives the waits between reconnects: Min, twice that, and so on up to Max.
type Backoff struct {
	Min, Max time.Duration
	next     time.Duration
}

func (b *Backoff) Next() time.Duration {
	if b.next == 0 {
		b.next = b.Min
	}
	d := min(b.next, b.Max)
	b.next = min(2*d, b.Max)
	return d
}

func (b *Backoff) Reset() { b.next = 0 }
