package ha

import (
	"context"
	"encoding/json"
	"log"
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/Vybo/reflbo-stats-win/internal/config"
	"github.com/Vybo/reflbo-stats-win/internal/mqtt"
	"github.com/Vybo/reflbo-stats-win/internal/source"
)

// Hub is what the publisher reads; *server.Hub has it.
type Hub interface {
	Config() config.Config
	Sample() source.Sample
	Name() string
	Version() string
	ReadingsVersion() uint64
	SetHAInterval(ms int)
}

// Options are the publisher's.
type Options struct {
	Hub       Hub
	DeviceID  string
	Open      func(sealed string) (string, error) // config.OpenPassword; an error counts as no password
	SwitchOff func() error                        // saves HA off (a device deleted in HA); called in a goroutine
	Log       *log.Logger                         // nil: log.Default(); never given the password
}

// Status is the publisher's, for the page and the tray.
type Status struct {
	State    string     `json:"state"`     // "off", "connecting", "connected", "error"
	Error    string     `json:"error"`     // in the page's words, or ""
	LastSent *time.Time `json:"last_sent"` // the last state sent; nil before the first
}

const (
	keepAlive  = 30 * time.Second
	birthTopic = "homeassistant/status"
)

// Publisher keeps a session with the broker in Hub.Config().HA and publishes the readings to it (spec §6a).
type Publisher struct {
	o       Options
	log     *log.Logger
	changed chan struct{}

	mu     sync.Mutex
	status Status

	// waits, shortened by the tests
	collect        time.Duration
	birthDelay     func() time.Duration
	afterDiscovery time.Duration
	refusedWait    time.Duration
	backoff        mqtt.Backoff
	quitWait       time.Duration
}

func New(o Options) *Publisher {
	l := o.Log
	if l == nil {
		l = log.Default()
	}
	return &Publisher{
		o: o, log: l, changed: make(chan struct{}, 1), status: Status{State: "off"},
		collect:        2 * time.Second,
		birthDelay:     func() time.Duration { return time.Second + rand.N(4*time.Second) },
		afterDiscovery: 1500 * time.Millisecond,
		refusedWait:    5 * time.Minute,
		backoff:        mqtt.Backoff{Min: time.Second, Max: time.Minute},
		quitWait:       time.Second,
	}
}

// Changed says the settings may have changed; the publisher looks at once. It never blocks.
func (p *Publisher) Changed() {
	select {
	case p.changed <- struct{}{}:
	default:
	}
}

func (p *Publisher) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}

func (p *Publisher) DeviceID() string { return p.o.DeviceID }

func (p *Publisher) setStatus(state, err string) {
	p.mu.Lock()
	p.status.State, p.status.Error = state, err
	p.mu.Unlock()
}

func (p *Publisher) sent(at time.Time) {
	p.mu.Lock()
	p.status.LastSent = &at
	p.mu.Unlock()
}

// ending says why a session ended.
type ending int

const (
	endSettings ending = iota // the settings call for another session, or for none
	endFailed                 // it couldn't connect, or the connection ended
	endQuit                   // Run's ctx ended
)

// Run keeps the session the settings ask for until ctx ends.
func (p *Publisher) Run(ctx context.Context) {
	for ctx.Err() == nil {
		cfg := p.o.Hub.Config()
		if !cfg.HA.Enabled {
			p.setStatus("off", "")
			p.o.Hub.SetHAInterval(0)
			p.wait(ctx, time.Second)
			continue
		}
		end, err := p.session(ctx, cfg)
		switch end {
		case endQuit:
			return
		case endFailed:
			p.setStatus("error", err.Error())
			p.o.Hub.SetHAInterval(0)
			p.wait(ctx, p.backoff.Next())
		}
	}
}

// wait waits d, or until Changed or ctx.
func (p *Publisher) wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-p.changed:
	case <-t.C:
	}
}

// sameSession says whether two settings keep one session: everything but the interval matches.
func sameSession(a, b config.HomeAssistant) bool {
	a.IntervalS, b.IntervalS = 0, 0
	a.Problem, b.Problem = "", ""
	return a == b
}

// session is one connection, from the dial to its end.
func (p *Publisher) session(ctx context.Context, cfg config.Config) (ending, error) {
	ha := cfg.HA
	t := TopicsFor(ha.Prefix, p.o.DeviceID)
	p.setStatus("connecting", "")
	password, err := p.o.Open(ha.Password)
	if err != nil {
		p.log.Printf("home assistant: the saved password can't be opened (%v); connecting without it", err)
		password = ""
	}
	conn, err := mqtt.Dial(ctx, mqtt.Options{
		Addr: net.JoinHostPort(ha.Host, strconv.Itoa(ha.Port)), ClientID: "reflbostats" + p.o.DeviceID,
		Username: ha.Username, Password: password, KeepAlive: keepAlive,
		Will: &mqtt.Message{Topic: t.Availability, Payload: []byte("offline"), Retain: true},
	})
	if err != nil {
		if ctx.Err() != nil {
			return endQuit, ctx.Err()
		}
		return endFailed, err
	}
	s := &live{p: p, ctx: ctx, conn: conn, ha: ha, t: t}
	end, err := s.run()
	conn.Close()
	return end, err
}

// live is a connected session's state, owned by Run's goroutine.
type live struct {
	p    *Publisher
	ctx  context.Context
	conn *mqtt.Conn
	ha   config.HomeAssistant
	t    Topics

	carried    map[string]bool // the component ids the last config carried as entities
	rv         uint64          // the readings' version the last config carried
	sentStatus source.Status   // HWiNFO's status as last published; "" before the first
	extra      *time.Timer     // the state once more after a discovery
	birth      *time.Timer     // discovery again after HA's birth
}

func (s *live) publish(m mqtt.Message, qos byte) error { return s.conn.Publish(s.ctx, m, qos) }

// fail turns a publish's error into the session's end.
func (s *live) fail(err error) (ending, error) {
	if s.ctx.Err() != nil {
		return endQuit, s.ctx.Err()
	}
	return endFailed, err
}

func (s *live) run() (ending, error) {
	p := s.p
	if err := s.conn.Subscribe(s.ctx, birthTopic, s.t.Config); err != nil {
		return s.fail(err)
	}
	s.carried = s.collect()
	if err := s.discover(); err != nil {
		return s.fail(err)
	}
	if err := s.publish(mqtt.Message{Topic: s.t.Availability, Payload: []byte("online"), Retain: true}, 1); err != nil {
		return s.fail(err)
	}
	if err := s.followHWiNFO(); err != nil {
		return s.fail(err)
	}
	p.o.Hub.SetHAInterval(s.ha.IntervalS * 1000)
	p.setStatus("connected", "")

	every := time.NewTicker(time.Duration(s.ha.IntervalS) * time.Second)
	defer every.Stop()
	second := time.NewTicker(time.Second)
	defer second.Stop()
	defer s.stopTimers()
	restart := false // restart the state's ticker from the extra state
	for {
		select {
		case <-s.ctx.Done():
			return endQuit, s.ctx.Err()
		case <-s.conn.Done():
			return endFailed, s.conn.Err()
		case <-every.C:
			if err := s.sendState(); err != nil {
				return s.fail(err)
			}
		case <-second.C:
			if err := s.followHWiNFO(); err != nil {
				return s.fail(err)
			}
			if p.o.Hub.ReadingsVersion() != s.rv {
				if err := s.discover(); err != nil {
					return s.fail(err)
				}
			}
		case <-timerC(s.extra):
			s.extra = nil
			if err := s.sendState(); err != nil {
				return s.fail(err)
			}
			if restart {
				every.Reset(time.Duration(s.ha.IntervalS) * time.Second)
				restart = false
			}
		case <-timerC(s.birth):
			s.birth = nil
			if err := s.discover(); err != nil {
				return s.fail(err)
			}
		case <-p.changed:
			next := p.o.Hub.Config().HA
			if !next.Enabled || !sameSession(s.ha, next) {
				s.goodbye()
				return endSettings, nil
			}
			if next.IntervalS != s.ha.IntervalS {
				s.ha.IntervalS = next.IntervalS
				p.o.Hub.SetHAInterval(next.IntervalS * 1000)
				every.Stop()
				restart = true
				if err := s.discover(); err != nil {
					return s.fail(err)
				}
			}
		case m := <-s.conn.Messages():
			if m.Topic == birthTopic && string(m.Payload) == "online" {
				if s.birth != nil {
					s.birth.Stop()
				}
				s.birth = time.NewTimer(p.birthDelay())
			}
			// a non-empty config on its own topic is the app's own echo
		}
	}
}

// timerC is a timer's channel, or nil (never ready) for no timer.
func timerC(t *time.Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C
}

func (s *live) stopTimers() {
	for _, t := range []*time.Timer{s.extra, s.birth} {
		if t != nil {
			t.Stop()
		}
	}
}

// collect waits up to collect for the retained config, and gives the entities it carries.
func (s *live) collect() map[string]bool {
	t := time.NewTimer(s.p.collect)
	defer t.Stop()
	for {
		select {
		case m := <-s.conn.Messages():
			if m.Topic == s.t.Config && m.Retain {
				return Components(m.Payload)
			}
		case <-t.C:
			return map[string]bool{}
		case <-s.conn.Done():
			return map[string]bool{}
		case <-s.ctx.Done():
			return map[string]bool{}
		}
	}
}

// discover publishes the discovery config, and the state once more afterDiscovery later.
func (s *live) discover() error {
	hub := s.p.o.Hub
	rv := hub.ReadingsVersion()
	cfg := hub.Config()
	payload, now := Discovery(Device{ID: s.p.o.DeviceID, Name: hub.Name(), Version: hub.Version()}, s.t, cfg.Readings,
		s.ha.IntervalS, s.carried)
	if err := s.publish(mqtt.Message{Topic: s.t.Config, Payload: payload, Retain: true}, 1); err != nil {
		return err
	}
	s.carried, s.rv = now, rv
	if s.extra != nil {
		s.extra.Stop()
	}
	s.extra = time.NewTimer(s.p.afterDiscovery)
	return nil
}

// followHWiNFO publishes HWiNFO's status when it changed; the first known one brings the first state.
func (s *live) followHWiNFO() error {
	st := s.p.o.Hub.Sample().Status
	if st == "" || st == s.sentStatus {
		return nil
	}
	if err := s.publish(mqtt.Message{Topic: s.t.HWiNFO, Payload: []byte(st), Retain: true}, 1); err != nil {
		return err
	}
	first := s.sentStatus == ""
	s.sentStatus = st
	if first {
		return s.sendState()
	}
	return nil
}

// sendState publishes the values, as the boards get them; nothing before the hub's first sample.
func (s *live) sendState() error {
	hub := s.p.o.Hub
	sample := hub.Sample()
	if sample.Status == "" {
		return nil
	}
	data, err := json.Marshal(source.Values(hub.Config().Readings, sample))
	if err != nil {
		return err
	}
	if err := s.publish(mqtt.Message{Topic: s.t.State, Payload: data}, 0); err != nil {
		return err
	}
	s.p.sent(time.Now())
	return nil
}

// goodbye says offline and disconnects, within quitWait.
func (s *live) goodbye() {
	ctx, cancel := context.WithTimeout(context.Background(), s.p.quitWait)
	defer cancel()
	s.conn.Publish(ctx, mqtt.Message{Topic: s.t.Availability, Payload: []byte("offline"), Retain: true}, 1)
	s.conn.Disconnect()
}
