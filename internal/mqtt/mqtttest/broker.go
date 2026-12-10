// Package mqtttest is a small MQTT 3.1.1 broker for tests: one listener on 127.0.0.1, retained messages,
// subscriptions by exact topic or a trailing /#, wills, and knobs to refuse, stay silent and drop. It is written
// from the standard, not from the client's code, so a misreading shared by both can't hide.
package mqtttest

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// Pub is a PUBLISH a client sent.
type Pub struct {
	ClientID, Topic string
	Payload         []byte
	QoS             byte
	Retain          bool
}

// Connect is a CONNECT as the broker read it.
type Connect struct {
	ClientID, Username, Password string
	HasUsername, HasPassword     bool
	KeepAlive                    uint16
	Clean                        bool
	Will                         *Pub
}

// Broker is the broker. Host and Port are where it listens.
type Broker struct {
	Host string
	Port int

	l  net.Listener
	wg sync.WaitGroup

	mu          sync.Mutex
	login       *[2]string
	refuse      byte
	noPings     bool
	hold        bool
	deny        map[string]bool
	retained    map[string][]byte
	published   []Pub
	connects    []Connect
	disconnects int
	clients     map[*session]bool
}

type session struct {
	nc   net.Conn
	wmu  sync.Mutex
	id   string
	subs []string // under the broker's mu
}

// Start listens on 127.0.0.1 and closes everything when the test ends.
func Start(t testing.TB) *Broker {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := l.Addr().(*net.TCPAddr)
	b := &Broker{Host: "127.0.0.1", Port: a.Port, l: l, deny: map[string]bool{}, retained: map[string][]byte{},
		clients: map[*session]bool{}}
	b.wg.Add(1)
	go b.accept()
	t.Cleanup(func() {
		l.Close()
		b.Drop()
		b.wg.Wait()
	})
	return b
}

func (b *Broker) Addr() string { return net.JoinHostPort(b.Host, itoa(b.Port)) }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}

// SetLogin makes any other login get CONNACK 5 from then on.
func (b *Broker) SetLogin(user, pass string) {
	b.mu.Lock()
	b.login = &[2]string{user, pass}
	b.mu.Unlock()
}

// RefuseWith answers every CONNECT with this code; 0 accepts again.
func (b *Broker) RefuseWith(code byte) { b.mu.Lock(); b.refuse = code; b.mu.Unlock() }

// PingReplies answers PINGREQs while on, as it does at first.
func (b *Broker) PingReplies(on bool) { b.mu.Lock(); b.noPings = !on; b.mu.Unlock() }

// HoldAcks withholds PUBACKs while on; a withheld one is never sent.
func (b *Broker) HoldAcks(on bool) { b.mu.Lock(); b.hold = on; b.mu.Unlock() }

// DenySubscribe answers a subscription to this filter with 0x80 from then on.
func (b *Broker) DenySubscribe(filter string) { b.mu.Lock(); b.deny[filter] = true; b.mu.Unlock() }

func (b *Broker) SetRetained(topic string, payload []byte) {
	b.mu.Lock()
	b.retained[topic] = append([]byte(nil), payload...)
	b.mu.Unlock()
}

func (b *Broker) Retained(topic string) ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.retained[topic]
	return append([]byte(nil), p...), ok
}

// Publish publishes as another client would, Home Assistant say.
func (b *Broker) Publish(topic string, payload []byte, retain bool) {
	b.route(topic, payload, retain)
}

// Published is every PUBLISH a client sent, in order.
func (b *Broker) Published() []Pub {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Pub(nil), b.published...)
}

// Connects is every CONNECT, in order.
func (b *Broker) Connects() []Connect {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Connect(nil), b.connects...)
}

// Disconnects counts the clean DISCONNECTs.
func (b *Broker) Disconnects() int { b.mu.Lock(); defer b.mu.Unlock(); return b.disconnects }

// Clients counts the clients connected now.
func (b *Broker) Clients() int { b.mu.Lock(); defer b.mu.Unlock(); return len(b.clients) }

// Drop closes every client's connection, as a broker's restart would; their wills are published.
func (b *Broker) Drop() {
	b.mu.Lock()
	var all []*session
	for s := range b.clients {
		all = append(all, s)
	}
	b.mu.Unlock()
	for _, s := range all {
		s.nc.Close()
	}
}

// Eventually polls cond every 10 ms for 5 s.
func Eventually(t testing.TB, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

func (b *Broker) accept() {
	defer b.wg.Done()
	for {
		nc, err := b.l.Accept()
		if err != nil {
			return
		}
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			b.serve(nc)
		}()
	}
}

// read reads one packet: its first byte and its body (§2.2.3's remaining length, up to four bytes).
func read(r *bufio.Reader) (byte, []byte, error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	n, shift := 0, 0
	for i := 0; ; i++ {
		if i == 4 {
			return 0, nil, errors.New("length too long")
		}
		c, err := r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		n |= int(c&0x7f) << shift
		shift += 7
		if c < 0x80 {
			break
		}
	}
	body := make([]byte, n)
	_, err = io.ReadFull(r, body)
	return first, body, err
}

func frame(first byte, body []byte) []byte {
	out := []byte{first}
	n := len(body)
	for {
		c := byte(n & 0x7f)
		n >>= 7
		if n > 0 {
			out = append(out, c|0x80)
			continue
		}
		out = append(out, c)
		break
	}
	return append(out, body...)
}

// field reads a two-byte length and that many bytes.
func field(p *[]byte) (string, bool) {
	if len(*p) < 2 {
		return "", false
	}
	n := int((*p)[0])<<8 | int((*p)[1])
	if len(*p) < 2+n {
		return "", false
	}
	s := string((*p)[2 : 2+n])
	*p = (*p)[2+n:]
	return s, true
}

func parseConnect(p []byte) (Connect, bool) {
	var c Connect
	if name, ok := field(&p); !ok || name != "MQTT" || len(p) < 4 || p[0] != 4 {
		return c, false
	}
	flags := p[1]
	c.KeepAlive = uint16(p[2])<<8 | uint16(p[3])
	c.Clean = flags&0x02 != 0
	p = p[4:]
	var ok bool
	if c.ClientID, ok = field(&p); !ok {
		return c, false
	}
	if flags&0x04 != 0 {
		w := &Pub{ClientID: c.ClientID, QoS: flags >> 3 & 0x03, Retain: flags&0x20 != 0}
		var payload string
		if w.Topic, ok = field(&p); !ok {
			return c, false
		}
		if payload, ok = field(&p); !ok {
			return c, false
		}
		w.Payload = []byte(payload)
		c.Will = w
	}
	if flags&0x80 != 0 {
		c.HasUsername = true
		if c.Username, ok = field(&p); !ok {
			return c, false
		}
	}
	if flags&0x40 != 0 {
		c.HasPassword = true
		if c.Password, ok = field(&p); !ok {
			return c, false
		}
	}
	return c, true
}

func (b *Broker) serve(nc net.Conn) {
	defer nc.Close()
	r := bufio.NewReader(nc)
	nc.SetReadDeadline(time.Now().Add(5 * time.Second))
	first, body, err := read(r)
	if err != nil || first != 0x10 {
		return
	}
	c, ok := parseConnect(body)
	if !ok {
		return
	}
	s := &session{nc: nc, id: c.ClientID}
	b.mu.Lock()
	b.connects = append(b.connects, c)
	code := b.refuse
	if code == 0 && b.login != nil && (!c.HasUsername || c.Username != b.login[0] || c.Password != b.login[1]) {
		code = 5
	}
	if code == 0 {
		b.clients[s] = true
	}
	b.mu.Unlock()
	s.send([]byte{0x20, 0x02, 0x00, code})
	if code != 0 {
		return
	}

	clean := false
	defer func() {
		b.mu.Lock()
		delete(b.clients, s)
		b.mu.Unlock()
		if !clean && c.Will != nil {
			b.route(c.Will.Topic, c.Will.Payload, c.Will.Retain)
		}
	}()
	for {
		if c.KeepAlive > 0 {
			nc.SetReadDeadline(time.Now().Add(time.Duration(c.KeepAlive) * 1500 * time.Millisecond))
		} else {
			nc.SetReadDeadline(time.Time{})
		}
		first, body, err := read(r)
		if err != nil {
			return
		}
		switch first >> 4 {
		case 3: // PUBLISH
			qos := first >> 1 & 0x03
			topic, ok := field(&body)
			if !ok || qos > 1 {
				return
			}
			var id []byte
			if qos == 1 {
				if len(body) < 2 {
					return
				}
				id, body = body[:2], body[2:]
			}
			retain := first&0x01 != 0
			b.mu.Lock()
			b.published = append(b.published, Pub{ClientID: c.ClientID, Topic: topic,
				Payload: append([]byte(nil), body...), QoS: qos, Retain: retain})
			hold := b.hold
			b.mu.Unlock()
			b.route(topic, body, retain)
			if qos == 1 && !hold {
				s.send(append([]byte{0x40, 0x02}, id...))
			}
		case 8: // SUBSCRIBE
			if len(body) < 2 {
				return
			}
			id, rest := body[:2], body[2:]
			var codes []byte
			var granted []string
			for len(rest) > 0 {
				f, ok := field(&rest)
				if !ok || len(rest) < 1 {
					return
				}
				rest = rest[1:]
				b.mu.Lock()
				denied := b.deny[f]
				if !denied {
					s.subs = append(s.subs, f)
				}
				b.mu.Unlock()
				if denied {
					codes = append(codes, 0x80)
				} else {
					codes = append(codes, 0x00)
					granted = append(granted, f)
				}
			}
			s.send(frame(0x90, append(append([]byte(nil), id...), codes...)))
			for _, f := range granted {
				b.mu.Lock()
				var topics []string
				for t := range b.retained {
					if matches(f, t) {
						topics = append(topics, t)
					}
				}
				msgs := map[string][]byte{}
				for _, t := range topics {
					msgs[t] = b.retained[t]
				}
				b.mu.Unlock()
				for t, p := range msgs {
					s.send(publish(t, p, true))
				}
			}
		case 12: // PINGREQ
			b.mu.Lock()
			reply := !b.noPings
			b.mu.Unlock()
			if reply {
				s.send([]byte{0xd0, 0x00})
			}
		case 14: // DISCONNECT
			clean = true
			b.mu.Lock()
			b.disconnects++
			b.mu.Unlock()
			return
		}
	}
}

func publish(topic string, payload []byte, retain bool) []byte {
	body := binary.BigEndian.AppendUint16(nil, uint16(len(topic)))
	body = append(append(body, topic...), payload...)
	first := byte(0x30)
	if retain {
		first |= 0x01
	}
	return frame(first, body)
}

// route stores a retained message and sends it on, at QoS 0 with RETAIN clear, to every subscriber.
func (b *Broker) route(topic string, payload []byte, retain bool) {
	b.mu.Lock()
	if retain {
		if len(payload) == 0 {
			delete(b.retained, topic)
		} else {
			b.retained[topic] = append([]byte(nil), payload...)
		}
	}
	var to []*session
	for s := range b.clients {
		for _, f := range s.subs {
			if matches(f, topic) {
				to = append(to, s)
				break
			}
		}
	}
	b.mu.Unlock()
	p := publish(topic, payload, false)
	for _, s := range to {
		s.send(p)
	}
}

func matches(filter, topic string) bool {
	if base, ok := strings.CutSuffix(filter, "/#"); ok {
		return topic == base || strings.HasPrefix(topic, base+"/")
	}
	return filter == topic
}

func (s *session) send(p []byte) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.nc.SetWriteDeadline(time.Now().Add(5 * time.Second))
	s.nc.Write(p)
}
