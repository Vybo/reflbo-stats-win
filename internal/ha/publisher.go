package ha

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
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
	keepAlive    = 30 * time.Second
	birthTopic   = "homeassistant/status"
	removeWait   = 5 * time.Second // a Remove's own connection, and its empty publishes
	lostLasting  = time.Minute     // a connection up this long starts the backoff again
	deletedInHA  = "deleted in Home Assistant"
	refusedLogin = "the broker refused the login"
	refusedSubs  = "the broker refused the subscriptions (check its ACL)"
)

var errQuitting = errors.New("the app is quitting")

// Publisher keeps a session with the broker in Hub.Config().HA and publishes the readings to it (spec §6a).
type Publisher struct {
	o       Options
	log     *log.Logger
	changed chan struct{}
	removes chan removeRequest
	stopped chan struct{} // closed when Run returns

	mu        sync.Mutex
	status    Status
	lostUntil time.Time // while the status is a lost connection: when it tries again

	// waits, shortened by the tests
	collect        time.Duration
	birthDelay     func() time.Duration
	afterDiscovery time.Duration
	refusedWait    time.Duration
	backoff        mqtt.Backoff
	quitWait       time.Duration
	dialTimeout    time.Duration
}

func New(o Options) *Publisher {
	l := o.Log
	if l == nil {
		l = log.Default()
	}
	return &Publisher{
		o: o, log: l, changed: make(chan struct{}, 1), removes: make(chan removeRequest), stopped: make(chan struct{}),
		status:         Status{State: "off"},
		collect:        2 * time.Second,
		birthDelay:     func() time.Duration { return time.Second + rand.N(4*time.Second) },
		afterDiscovery: 1500 * time.Millisecond,
		refusedWait:    5 * time.Minute,
		backoff:        mqtt.Backoff{Min: time.Second, Max: time.Minute},
		quitWait:       time.Second,
		dialTimeout:    10 * time.Second,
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
	s := p.status
	if !p.lostUntil.IsZero() {
		n := max(1, int(math.Ceil(time.Until(p.lostUntil).Seconds())))
		s.Error = fmt.Sprintf("the connection was lost, trying again in %d s", n)
	}
	return s
}

func (p *Publisher) DeviceID() string { return p.o.DeviceID }

func (p *Publisher) setStatus(state, err string) {
	p.mu.Lock()
	p.status.State, p.status.Error = state, err
	p.lostUntil = time.Time{}
	p.mu.Unlock()
}

func (p *Publisher) setLost(retry time.Duration) {
	p.mu.Lock()
	p.status.State, p.status.Error = "error", ""
	p.lostUntil = time.Now().Add(retry)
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
	endQuit                   // Run's ctx ended
	endDeleted                // HA deleted the device: stay off until HA is seen off
	endRemoved                // Remove emptied the broker: stay off until HA is seen off
	endRefused                // the login or the subscriptions were refused: wait for new settings
	endFailed                 // it couldn't connect
	endLost                   // a connection ended
)

// result is how a session ended, and the status's words for a failure.
type result struct {
	end ending
	msg string
	up  time.Duration // how long it was connected
}

// Run keeps the session the settings ask for until ctx ends.
func (p *Publisher) Run(ctx context.Context) {
	defer close(p.stopped)
	held, deleted := false, false    // held: off after a deletion or a Remove, until HA is seen off
	var failed *config.HomeAssistant // the settings the last attempt failed with, refused included
	for ctx.Err() == nil {
		cfg := p.o.Hub.Config()
		if !cfg.HA.Enabled {
			held = false
		}
		if !cfg.HA.Enabled || held {
			failed = nil
			if deleted {
				p.setStatus("off", deletedInHA)
			} else {
				p.setStatus("off", "")
			}
			p.o.Hub.SetHAInterval(0)
			if req, ok := p.wait(ctx, time.Second, nil); ok && p.removeOnce(ctx, req) {
				held, deleted = true, false
			}
			continue
		}
		deleted = false
		// A retry of the settings that just failed keeps saying why, rather than "connecting" for a whole dial.
		retry := failed != nil && sameSession(*failed, cfg.HA)
		failed = nil
		r := p.session(ctx, cfg, retry)
		var d time.Duration
		var same *config.HomeAssistant
		switch r.end {
		case endQuit:
			return
		case endSettings:
			continue
		case endDeleted:
			held, deleted = true, true
			continue
		case endRemoved:
			held = true
			continue
		case endRefused:
			p.setStatus("error", r.msg)
			d, same, failed = p.refusedWait, &cfg.HA, &cfg.HA
		case endFailed:
			d, failed = p.backoff.Next(), &cfg.HA
			p.setStatus("error", r.msg)
		case endLost:
			if r.up >= lostLasting {
				p.backoff.Reset()
			}
			d = p.backoff.Next()
			p.setLost(d)
		}
		p.o.Hub.SetHAInterval(0)
		if req, ok := p.wait(ctx, d, same); ok && p.removeOnce(ctx, req) {
			held = true
		}
	}
}

// wait waits d, or until ctx, a Remove, or Changed; with same, only a Changed that finds settings other than
// same ends it.
func (p *Publisher) wait(ctx context.Context, d time.Duration, same *config.HomeAssistant) (removeRequest, bool) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return removeRequest{}, false
		case <-t.C:
			return removeRequest{}, false
		case req := <-p.removes:
			return req, true
		case <-p.changed:
			if same == nil {
				return removeRequest{}, false
			}
			now := p.o.Hub.Config().HA
			now.Problem = same.Problem
			if now != *same {
				return removeRequest{}, false
			}
		}
	}
}

// removeRequest is a Remove waiting for Run's goroutine.
type removeRequest struct {
	ctx   context.Context
	reply chan error // buffered: Run never waits on a caller that has gone
}

// Remove takes the device out of Home Assistant: an empty retained config, and the availability and HWiNFO
// topics emptied, then a clean disconnect. Connected, it uses the session; otherwise one connection with the
// saved settings. The publisher then stays off until it sees HA off in the settings. Its errors are the page's.
func (p *Publisher) Remove(ctx context.Context) error {
	req := removeRequest{ctx: ctx, reply: make(chan error, 1)}
	select {
	case p.removes <- req:
	case <-ctx.Done():
		return p.unreachable()
	case <-p.stopped:
		return errQuitting
	}
	select {
	case err := <-req.reply:
		return err
	case <-ctx.Done():
		return p.unreachable()
	case <-p.stopped:
		return errQuitting
	}
}

// unreachable is a Remove's error when the broker didn't answer in time.
func (p *Publisher) unreachable() error {
	ha := p.o.Hub.Config().HA
	if strings.TrimSpace(ha.Host) == "" {
		return errors.New("set the broker first")
	}
	return fmt.Errorf("can't reach %s", addrOf(ha))
}

func addrOf(ha config.HomeAssistant) string { return net.JoinHostPort(ha.Host, strconv.Itoa(ha.Port)) }

// dialError is a failed Dial in the page's words.
func dialError(err error, addr string) string {
	var refused *mqtt.RefusedError
	switch {
	case errors.As(err, &refused) && refused.Login():
		return refusedLogin
	case errors.As(err, &refused):
		return refused.Error()
	}
	return "can't reach " + addr
}

// removeCtx ends with the request's ctx, with Run's, or after removeWait.
func removeCtx(run, req context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(req, removeWait)
	stop := context.AfterFunc(run, cancel)
	return ctx, func() { stop(); cancel() }
}

// emptyTopics empties the device's retained topics.
func emptyTopics(ctx context.Context, conn *mqtt.Conn, t Topics) error {
	for _, topic := range []string{t.Config, t.Availability, t.HWiNFO} {
		if err := conn.Publish(ctx, mqtt.Message{Topic: topic, Retain: true}, 1); err != nil {
			return err
		}
	}
	return nil
}

// removeOnce serves a Remove while there is no session, with one connection of its own; true once it removed.
func (p *Publisher) removeOnce(run context.Context, req removeRequest) bool {
	if req.ctx.Err() != nil {
		return false
	}
	ha := p.o.Hub.Config().HA
	if strings.TrimSpace(ha.Host) == "" {
		req.reply <- errors.New("set the broker first")
		return false
	}
	ctx, cancel := removeCtx(run, req.ctx)
	defer cancel()
	conn, err := mqtt.Dial(ctx, mqtt.Options{Addr: addrOf(ha), ClientID: "reflbostats" + p.o.DeviceID,
		Username: ha.Username, Password: p.password(ha)})
	if err != nil {
		req.reply <- errors.New(dialError(err, addrOf(ha)))
		return false
	}
	err = emptyTopics(ctx, conn, TopicsFor(ha.Prefix, p.o.DeviceID))
	conn.Disconnect()
	if err != nil {
		req.reply <- fmt.Errorf("can't reach %s", addrOf(ha))
		return false
	}
	p.setStatus("off", "")
	req.reply <- nil
	return true
}

// password opens the saved password; one that can't be opened counts as none.
func (p *Publisher) password(ha config.HomeAssistant) string {
	plain, err := p.o.Open(ha.Password)
	if err != nil {
		p.log.Printf("home assistant: the saved password can't be opened (%v); connecting without it", err)
		return ""
	}
	return plain
}

// sameSession says whether two settings keep one session: everything but the interval matches.
func sameSession(a, b config.HomeAssistant) bool {
	a.IntervalS, b.IntervalS = 0, 0
	a.Problem, b.Problem = "", ""
	return a == b
}

// dial connects with ha's settings. New settings for another session, or none, cut it short (settings true);
// a Changed it takes that doesn't is handed on, so the session still sees it.
func (p *Publisher) dial(ctx context.Context, ha config.HomeAssistant, o mqtt.Options) (conn *mqtt.Conn, settings bool,
	err error) {
	dialCtx, cancel := context.WithTimeout(ctx, p.dialTimeout)
	defer cancel()
	watching, took := make(chan struct{}), false
	go func() {
		defer close(watching)
		for {
			select {
			case <-dialCtx.Done():
				return
			case <-p.changed:
				took = true
				if now := p.o.Hub.Config().HA; !now.Enabled || !sameSession(now, ha) {
					settings = true
					cancel()
					return
				}
			}
		}
	}()
	conn, err = mqtt.Dial(dialCtx, o)
	cancel()
	<-watching
	if took {
		p.Changed() // a connected session acts on it; a cut one finds the new settings anyway
	}
	return conn, settings, err
}

// session is one connection, from the dial to its end. A retry keeps the status the last attempt left.
func (p *Publisher) session(ctx context.Context, cfg config.Config, retry bool) result {
	ha := cfg.HA
	t := TopicsFor(ha.Prefix, p.o.DeviceID)
	if !retry {
		p.setStatus("connecting", "")
	}
	conn, settings, err := p.dial(ctx, ha, mqtt.Options{
		Addr: addrOf(ha), ClientID: "reflbostats" + p.o.DeviceID,
		Username: ha.Username, Password: p.password(ha), KeepAlive: keepAlive,
		Will: &mqtt.Message{Topic: t.Availability, Payload: []byte("offline"), Retain: true},
	})
	if err != nil {
		var refused *mqtt.RefusedError
		switch {
		case ctx.Err() != nil:
			return result{end: endQuit}
		case settings:
			return result{end: endSettings}
		case errors.As(err, &refused) && refused.Login():
			return result{end: endRefused, msg: refusedLogin}
		}
		return result{end: endFailed, msg: dialError(err, addrOf(ha))}
	}
	s := &live{p: p, ctx: ctx, conn: conn, ha: ha, t: t}
	r := s.run()
	if r.end == endQuit {
		s.goodbye()
	}
	conn.Close()
	if !s.since.IsZero() {
		r.up = time.Since(s.since)
	}
	return r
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
	since      time.Time       // when it was connected
}

func (s *live) publish(m mqtt.Message, qos byte) error { return s.conn.Publish(s.ctx, m, qos) }

// fail turns a publish's error into the session's end.
func (s *live) fail(error) result {
	if s.ctx.Err() != nil {
		return result{end: endQuit}
	}
	return result{end: endLost}
}

func (s *live) run() result {
	p := s.p
	if err := s.conn.Subscribe(s.ctx, birthTopic, s.t.Config); err != nil {
		if errors.Is(err, mqtt.ErrSubscriptionRefused) {
			s.conn.Disconnect()
			return result{end: endRefused, msg: refusedSubs}
		}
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
	s.since = time.Now()

	every := time.NewTicker(time.Duration(s.ha.IntervalS) * time.Second)
	defer every.Stop()
	second := time.NewTicker(time.Second)
	defer second.Stop()
	defer s.stopTimers()
	restart := false // restart the state's ticker from the extra state
	for {
		select {
		case <-s.ctx.Done():
			return result{end: endQuit}
		case <-s.conn.Done():
			return result{end: endLost}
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
		case req := <-p.removes:
			if req.ctx.Err() != nil {
				continue
			}
			return s.remove(req)
		case <-p.changed:
			next := p.o.Hub.Config().HA
			if next.Enabled && next.Prefix != s.ha.Prefix {
				// HA watches one prefix: a config left under the old one would never be seen again
				ctx, cancel := context.WithTimeout(s.ctx, removeWait)
				s.conn.Publish(ctx, mqtt.Message{Topic: s.t.Config, Retain: true}, 1)
				cancel()
			}
			if !next.Enabled || !sameSession(s.ha, next) {
				s.goodbye()
				return result{end: endSettings}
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
			if m.Topic == s.t.Config && len(m.Payload) == 0 {
				// the app never empties its config in a session it goes on with: HA deleted the device
				if p.o.SwitchOff != nil {
					go func() {
						if err := p.o.SwitchOff(); err != nil {
							p.log.Printf("home assistant: switching off after a deletion in HA: %v", err)
						}
					}()
				}
				s.goodbye()
				return result{end: endDeleted}
			}
			// a non-empty config on its own topic is the app's own echo
		}
	}
}

// remove serves a Remove in the session.
func (s *live) remove(req removeRequest) result {
	ctx, cancel := removeCtx(s.ctx, req.ctx)
	defer cancel()
	err := emptyTopics(ctx, s.conn, s.t)
	s.conn.Disconnect()
	if err != nil {
		req.reply <- fmt.Errorf("can't reach %s", addrOf(s.ha))
		return s.fail(err)
	}
	s.p.setStatus("off", "")
	req.reply <- nil
	return result{end: endRemoved}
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
