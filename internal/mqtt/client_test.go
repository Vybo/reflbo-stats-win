package mqtt_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/Vybo/reflbo-stats-win/internal/mqtt"
	"github.com/Vybo/reflbo-stats-win/internal/mqtt/mqtttest"
)

func options(b *mqtttest.Broker) mqtt.Options {
	return mqtt.Options{Addr: b.Addr(), ClientID: "reflbostats61c11b68", Username: "u", Password: "p",
		KeepAlive: 30 * time.Second, Will: &mqtt.Message{Topic: "t", Payload: []byte("offline"), Retain: true}}
}

func dial(t *testing.T, o mqtt.Options) *mqtt.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := mqtt.Dial(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func next(t *testing.T, c *mqtt.Conn) mqtt.Message {
	t.Helper()
	select {
	case m := <-c.Messages():
		return m
	case <-time.After(3 * time.Second):
		t.Fatal("no message")
	}
	return mqtt.Message{}
}

func TestALoginWithAWillAndPublishes(t *testing.T) {
	b := mqtttest.Start(t)
	b.SetLogin("u", "p")
	c := dial(t, options(b))
	got := b.Connects()[0]
	if got.ClientID != "reflbostats61c11b68" || got.Username != "u" || got.Password != "p" || !got.HasUsername ||
		!got.HasPassword || got.KeepAlive != 30 || !got.Clean || got.Will == nil || got.Will.Topic != "t" ||
		string(got.Will.Payload) != "offline" || got.Will.QoS != 1 || !got.Will.Retain {
		t.Fatalf("connect: %+v (will %+v)", got, got.Will)
	}
	ctx := context.Background()
	if err := c.Publish(ctx, mqtt.Message{Topic: "cfg", Payload: []byte("{}"), Retain: true}, 1); err != nil {
		t.Fatal(err)
	}
	if p, ok := b.Retained("cfg"); !ok || string(p) != "{}" {
		t.Fatalf("retained: %q %v", p, ok)
	}
	if err := c.Publish(ctx, mqtt.Message{Topic: "state", Payload: []byte("1")}, 0); err != nil {
		t.Fatal(err)
	}
	mqtttest.Eventually(t, "the state published at QoS 0", func() bool {
		for _, p := range b.Published() {
			if p.Topic == "state" && p.QoS == 0 && !p.Retain {
				return true
			}
		}
		return false
	})

	o := options(b)
	o.Password = ""
	o.Will = nil
	o.ClientID = "other"
	b.SetLogin("u", "")
	dial(t, o)
	if got := b.Connects()[1]; !got.HasUsername || got.HasPassword {
		t.Fatalf("a login without a password: %+v", got)
	}
}

func TestRefusals(t *testing.T) {
	b := mqtttest.Start(t)
	b.SetLogin("u", "p")
	o := options(b)
	o.Password = "wrong"
	_, err := mqtt.Dial(context.Background(), o)
	var refused *mqtt.RefusedError
	if !errors.As(err, &refused) || refused.Code != 5 || !refused.Login() {
		t.Fatalf("a wrong password: %v", err)
	}
	b.RefuseWith(2)
	_, err = mqtt.Dial(context.Background(), options(b))
	if !errors.As(err, &refused) || refused.Code != 2 || refused.Login() || err.Error() != "the broker refused (code 2)" {
		t.Fatalf("code 2: %v", err)
	}
}

func TestSubscribingGetsTheRetainedThenTheEcho(t *testing.T) {
	b := mqtttest.Start(t)
	b.SetRetained("cfg", []byte(`{"a":1}`))
	c := dial(t, options(b))
	ctx := context.Background()
	if err := c.Subscribe(ctx, "cfg", "homeassistant/status"); err != nil {
		t.Fatal(err)
	}
	if m := next(t, c); m.Topic != "cfg" || string(m.Payload) != `{"a":1}` || !m.Retain {
		t.Fatalf("retained: %+v", m)
	}
	if err := c.Publish(ctx, mqtt.Message{Topic: "cfg", Payload: []byte(`{"a":2}`), Retain: true}, 1); err != nil {
		t.Fatal(err)
	}
	if m := next(t, c); m.Topic != "cfg" || string(m.Payload) != `{"a":2}` || m.Retain {
		t.Fatalf("echo: %+v", m)
	}
	b.Publish("homeassistant/status", []byte("online"), false)
	if m := next(t, c); m.Topic != "homeassistant/status" || string(m.Payload) != "online" {
		t.Fatalf("birth: %+v", m)
	}
}

func TestAQoS1PublishWaitsForItsAck(t *testing.T) {
	b := mqtttest.Start(t)
	c := dial(t, options(b))
	b.HoldAcks(true)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := c.Publish(ctx, mqtt.Message{Topic: "x", Payload: []byte("1")}, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held: %v", err)
	}
	b.HoldAcks(false)
	if err := c.Publish(context.Background(), mqtt.Message{Topic: "x", Payload: []byte("2")}, 1); err != nil {
		t.Fatal(err)
	}
}

func TestTheKeepAlive(t *testing.T) {
	b := mqtttest.Start(t)
	o := options(b)
	o.KeepAlive = time.Second
	c := dial(t, o)
	select {
	case <-c.Done():
		t.Fatalf("ended with pings answered: %v", c.Err())
	case <-time.After(2500 * time.Millisecond):
	}
	b.PingReplies(false)
	select {
	case <-c.Done():
		if c.Err() == nil {
			t.Fatal("ended without a reason")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("still up without ping replies")
	}
}

func TestDisconnectDropsTheWillAndCloseSendsIt(t *testing.T) {
	b := mqtttest.Start(t)
	dial(t, options(b)).Disconnect()
	mqtttest.Eventually(t, "a clean disconnect", func() bool { return b.Disconnects() == 1 })
	mqtttest.Eventually(t, "the client gone", func() bool { return b.Clients() == 0 })
	if _, ok := b.Retained("t"); ok {
		t.Fatal("the will was published after a Disconnect")
	}
	dial(t, options(b)).Close()
	mqtttest.Eventually(t, "the will", func() bool { p, ok := b.Retained("t"); return ok && string(p) == "offline" })
}

func TestAWaitEndsWithTheConnection(t *testing.T) {
	b := mqtttest.Start(t)
	c := dial(t, options(b))
	b.HoldAcks(true)
	done := make(chan error, 1)
	go func() { done <- c.Publish(context.Background(), mqtt.Message{Topic: "x", Payload: []byte("1")}, 1) }()
	time.Sleep(100 * time.Millisecond)
	b.Drop()
	select {
	case err := <-done:
		if !errors.Is(err, mqtt.ErrClosed) {
			t.Fatalf("the waiting publish: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the waiting publish didn't return")
	}
	start := time.Now()
	if err := c.Publish(context.Background(), mqtt.Message{Topic: "x"}, 1); !errors.Is(err, mqtt.ErrClosed) ||
		time.Since(start) > 100*time.Millisecond {
		t.Fatalf("after the end: %v in %v", err, time.Since(start))
	}
}

func TestADeniedSubscription(t *testing.T) {
	b := mqtttest.Start(t)
	b.DenySubscribe("homeassistant/status")
	c := dial(t, options(b))
	if err := c.Subscribe(context.Background(), "cfg", "homeassistant/status"); err == nil {
		t.Fatal("a refused subscription passed")
	}
}

func TestABigPayload(t *testing.T) {
	b := mqtttest.Start(t)
	c := dial(t, options(b))
	big := bytes.Repeat([]byte("0123456789"), 3000)
	if err := c.Publish(context.Background(), mqtt.Message{Topic: "big", Payload: big, Retain: true}, 1); err != nil {
		t.Fatal(err)
	}
	if p, _ := b.Retained("big"); !bytes.Equal(p, big) {
		t.Fatalf("got %d bytes", len(p))
	}
}

// silent is a port that accepts connections and never says a word, as a black-holing firewall or HA's web port does.
func silent(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		var held []net.Conn
		defer func() {
			for _, c := range held {
				c.Close()
			}
		}()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
		}
	}()
	return l.Addr().String()
}

func TestDialGivesUpOnASilentPort(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := mqtt.Dial(ctx, mqtt.Options{Addr: silent(t), ClientID: "x"}); err == nil {
		t.Fatal("a silent port connected")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestDialStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, err := mqtt.Dial(ctx, mqtt.Options{Addr: silent(t), ClientID: "x"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("took %v", d)
	}
}

func TestTheBackoff(t *testing.T) {
	b := mqtt.Backoff{Min: time.Second, Max: time.Minute}
	for _, want := range []int{1, 2, 4, 8, 16, 32, 60, 60} {
		if got := b.Next(); got != time.Duration(want)*time.Second {
			t.Fatalf("got %v, want %d s", got, want)
		}
	}
	b.Reset()
	if got := b.Next(); got != time.Second {
		t.Fatalf("after Reset: %v", got)
	}
}
