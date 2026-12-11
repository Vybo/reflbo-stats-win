package icue

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log"
	"os"
	"slices"
	"sync"
	"time"
	"unicode/utf8"
)

// iCUE's states, as the page and the tray name them.
const (
	OK          = "ok"
	NotRunning  = "not running"
	Stale       = "stale"       // the pipe is open, but iCUE stopped answering
	Unsupported = "unsupported" // an iCUE whose interface isn't the one this package knows
)

// ErrNotRunning: iCUE's pipe isn't there.
var ErrNotRunning = errors.New("iCUE isn't running")

var (
	errNoAnswer   = errors.New("iCUE doesn't answer")
	errNotOffered = errors.New("iCUE's pipe doesn't offer its sensors")
)

// Snapshot is what the reader has now.
type Snapshot struct {
	Status  string
	Detail  string   // why, when it can't be read and there is more to say than the status
	Sensors []Sensor // in iCUE's order; none unless the status is ok or stale
}

// Reader keeps one connection to iCUE and the latest sensors; Snapshot is safe from any goroutine.
type Reader struct {
	dial func() (io.ReadWriteCloser, error)
	log  *log.Logger

	every    time.Duration // GetSensors again, between iCUE's pushes of what changed
	patience time.Duration // the longest wait for an answer
	retry    time.Duration // the wait before connecting again
	later    time.Duration // the same after an interface this package doesn't know

	mu   sync.Mutex
	snap Snapshot
	at   map[string]int // a sensor's id → its index in snap.Sensors
}

// New reads iCUE's pipe; Run starts it.
func New(logger *log.Logger) *Reader { return newReader(dial, logger) }

func newReader(dial func() (io.ReadWriteCloser, error), logger *log.Logger) *Reader {
	return &Reader{dial: dial, log: logger, every: 5 * time.Second, patience: 10 * time.Second,
		retry: 2 * time.Second, later: time.Minute, snap: Snapshot{Status: NotRunning}}
}

// Snapshot is a copy of what the reader has now.
func (r *Reader) Snapshot() Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.snap
	s.Sensors = slices.Clone(r.snap.Sensors)
	return s
}

func (r *Reader) logf(format string, args ...any) {
	if r.log != nil {
		r.log.Printf(format, args...)
	}
}

// maxDetail bounds a reason, whatever made it: the server's text in it is already cut (peer).
const maxDetail = 512

// fail sets a state other than ok; a stale iCUE keeps its sensors, which the source then offers without values.
func (r *Reader) fail(status, detail string) {
	if len(detail) > maxDetail {
		n := maxDetail - len("…")
		for n > 0 && !utf8.RuneStart(detail[n]) {
			n--
		}
		detail = detail[:n] + "…"
	}
	r.mu.Lock()
	changed := status != r.snap.Status || detail != r.snap.Detail
	r.snap.Status, r.snap.Detail = status, detail
	if status != Stale {
		r.snap.Sensors, r.at = nil, nil
	}
	r.mu.Unlock()
	switch {
	case !changed:
	case detail != "":
		r.logf("iCUE: %s: %s", status, detail)
	default:
		r.logf("iCUE: %s", status)
	}
}

// replace takes GetSensors' answer.
func (r *Reader) replace(list []Sensor) {
	r.mu.Lock()
	was := r.snap.Status
	r.snap = Snapshot{Status: OK, Sensors: list}
	r.at = make(map[string]int, len(list))
	for i, s := range list {
		r.at[s.ID] = i
	}
	r.mu.Unlock()
	if was != OK {
		r.logf("iCUE: ok, %d readings", len(list))
	}
}

// update takes a sensor iCUE pushed because its value changed; one it hadn't listed comes after the others.
func (r *Reader) update(s Sensor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.snap.Status != OK {
		return
	}
	if i, ok := r.at[s.ID]; ok {
		r.snap.Sensors[i] = s
	} else if len(r.snap.Sensors) < maxSensors {
		r.at[s.ID] = len(r.snap.Sensors)
		r.snap.Sensors = append(r.snap.Sensors, s)
	}
}

// Run connects to iCUE, and again whenever the connection ends, until ctx ends.
func (r *Reader) Run(ctx context.Context) {
	for ctx.Err() == nil {
		wait := r.retry
		conn, err := r.dial()
		if err == nil {
			err = r.session(ctx, conn)
		}
		if ctx.Err() != nil {
			return
		}
		var u unsupported
		switch {
		case errors.As(err, &u):
			r.fail(Unsupported, err.Error())
			wait = r.later
		case errors.Is(err, errNoAnswer):
			r.fail(Stale, "")
		case errors.Is(err, ErrNotRunning), gone(err):
			r.fail(NotRunning, "")
		default: // errNotOffered, and what Windows says of the pipe
			r.fail(NotRunning, err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// session is one connection: QtRO's handshake, the object's definition, then GetSensors every few seconds and
// whenever iCUE sends a notification (its sensors changed), and the values iCUE pushes in between. It returns
// why it ended; ctx's end closes the pipe.
func (r *Reader) session(ctx context.Context, conn io.ReadWriteCloser) error {
	frames := make(chan frame)
	readErr := make(chan error, 1)
	stop := make(chan struct{})
	defer conn.Close() // after stop: it ends the read below
	defer close(stop)
	go func() {
		br := bufio.NewReaderSize(conn, 64<<10)
		for {
			f, err := readFrame(br)
			if err != nil {
				readErr <- err
				return
			}
			select {
			case frames <- f:
			case <-stop:
				return
			}
		}
	}()
	answer := time.NewTimer(r.patience) // the handshake, the list and the definition, then each GetSensors
	defer answer.Stop()
	write := func(b []byte) error { // a write iCUE doesn't take in time is iCUE not answering: stale
		if d, ok := conn.(interface{ SetWriteDeadline(time.Time) error }); ok {
			d.SetWriteDeadline(time.Now().Add(r.patience))
		}
		_, err := conn.Write(b)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return errNoAnswer
		}
		return err
	}
	next := func(want uint16) (frame, error) { // the next packet of a type, the others skipped
		for {
			select {
			case f := <-frames:
				if f.typ == want {
					return f, nil
				}
			case err := <-readErr:
				return frame{}, err
			case <-answer.C:
				return frame{}, errNoAnswer
			case <-ctx.Done():
				return frame{}, ctx.Err()
			}
		}
	}

	f, err := next(pktHandshake)
	if err != nil {
		return err
	}
	if err := parseHandshake(f.payload); err != nil {
		return err
	}
	if f, err = next(pktObjectList); err != nil {
		return err
	}
	if found, err := offers(f.payload); err != nil {
		return err
	} else if !found {
		return errNotOffered
	}
	if err := write(addObject()); err != nil {
		return err
	}
	var api iface
	for ours := false; !ours; {
		if f, err = next(pktInitDynamic); err != nil {
			return err
		}
		if api, ours, err = parseInit(f.payload); err != nil {
			return err
		}
	}

	var serial int32
	asked, again := false, false
	ask := func() error {
		serial++
		asked = true
		answer.Reset(r.patience)
		return write(invoke(api.getSensors, serial))
	}
	if err := ask(); err != nil {
		return err
	}
	tick := time.NewTicker(r.every)
	defer tick.Stop()
	for {
		select {
		case f := <-frames:
			switch f.typ {
			case pktInvokeReply:
				s, list, ours, err := parseReply(f.payload)
				if err != nil {
					return err
				}
				if !ours || !asked || s != serial {
					continue
				}
				asked = false
				answer.Stop()
				r.replace(list)
				if again {
					again = false
					if err := ask(); err != nil {
						return err
					}
				}
			case pktInvoke:
				sig, ours, err := parseSignal(f.payload, api)
				if err != nil {
					return err
				}
				switch {
				case !ours:
				case sig.index == api.sensorUpdated:
					r.update(sig.sensor)
				case sig.index == api.notification && asked:
					again = true
				case sig.index == api.notification:
					if err := ask(); err != nil {
						return err
					}
				}
			}
		case err := <-readErr:
			return err
		case <-tick.C:
			if !asked {
				if err := ask(); err != nil {
					return err
				}
			}
		case <-answer.C:
			return errNoAnswer
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
