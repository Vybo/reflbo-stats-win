package icue

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The ids are iCUE's shapes with made-up serials.
const hub = "vid<6940>pid<3135>serial<HUB00000000000000000000000000001>"

func linkID(kind, sn string) string {
	return hub + "senstype<" + kind + ">sensindex<0>sensorSN<" + sn + ">"
}

var (
	coolant     = Sensor{linkID("temperature", "COOLER000000000000000000001"), "iCUE LINK H150i RGB: Coolant Temp", "33 °C"}
	pump        = Sensor{linkID("pump", "COOLER000000000000000000001"), "iCUE LINK H150i RGB: Pump", "2482 RPM"}
	topFan      = Sensor{linkID("fan", "FAN0000000000000000000000001"), "Radiator Top Fan", "483 RPM"}
	cpuLoad     = Sensor{"vid<1b1c>pid<000002>serial<0>index<0>senstype<Load>sensindex<0>", "Load", "25 %"}
	fps         = Sensor{"vid<1b1c>pid<000009>serial<0>index<0>senstype<FPS>sensindex<0>", "FPS", "-1 "}
	someSensors = []Sensor{coolant, pump, topFan, cpuLoad, fps}
)

// From a capture of Qt's own replica (PySide6 6.9) talking to iCUE 5.51: what a dynamic replica of
// AutomationSdkIpc sends to acquire it, and to call GetSensors() (index 23) with serial 1.
func TestTheClientsPacketsAreQtsOwn(t *testing.T) {
	const qtAddObject = "270000000400200000004100750074006f006d006100740069006f006e00530064006b0049007000630001"
	const qtInvoke = "3a0000000600200000004100750074006f006d006100740069006f006e00530064006b0049007000630000000000170000000000000001000000ffffffff"
	if got := hex.EncodeToString(addObject()); got != qtAddObject {
		t.Fatalf("AddObject\n got %s\nwant %s", got, qtAddObject)
	}
	if got := hex.EncodeToString(invoke(23, 1)); got != qtInvoke {
		t.Fatalf("Invoke\n got %s\nwant %s", got, qtInvoke)
	}
}

func fast(r *Reader) *Reader {
	r.every, r.patience, r.retry, r.later = 50*time.Millisecond, 500*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond
	return r
}

// start runs the reader until the test ends.
func start(t *testing.T, r *Reader) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("Run didn't return after its context ended")
		}
	})
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

// dialer hands out one fake per connection, and then "not running".
type dialer struct {
	mu    sync.Mutex
	fakes []*fake
	conns []io.ReadWriteCloser
	dials int
}

func (d *dialer) add(f *fake, conn io.ReadWriteCloser) {
	d.mu.Lock()
	d.fakes = append(d.fakes, f)
	d.conns = append(d.conns, conn)
	d.mu.Unlock()
}

func (d *dialer) dial() (io.ReadWriteCloser, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dials++
	if len(d.conns) == 0 {
		return nil, ErrNotRunning
	}
	f, conn := d.fakes[0], d.conns[0]
	d.fakes, d.conns = d.fakes[1:], d.conns[1:]
	go f.serve()
	return conn, nil
}

func reading(t *testing.T, d def, list []Sensor) (*Reader, *fake) {
	f, conn := newFake(t, d, list)
	dl := &dialer{}
	dl.add(f, conn)
	r := fast(newReader(dl.dial, nil))
	start(t, r)
	return r, f
}

func value(r *Reader, id string) string {
	for _, s := range r.Snapshot().Sensors {
		if s.ID == id {
			return s.Value
		}
	}
	return ""
}

func TestASessionReadsTheSensorsAndFollowsWhatICUEPushes(t *testing.T) {
	d := realDef()
	r, f := reading(t, d, someSensors)
	eventually(t, "ok", func() bool { return r.Snapshot().Status == OK })
	if got := r.Snapshot(); !slices.Equal(got.Sensors, someSensors) || got.Detail != "" {
		t.Fatalf("snapshot %+v", got)
	}

	f.send(packet(pktInvoke, sensorUpdate(d, Sensor{coolant.ID, coolant.Name, "34 °C"})))
	eventually(t, "the pushed value", func() bool { return value(r, coolant.ID) == "34 °C" })
	added := Sensor{linkID("temperature", "FAN0000000000000000000000002"), "iCUE LINK QX RGB #2: Temp", "29 °C"}
	f.send(packet(pktInvoke, sensorUpdate(d, added)))
	eventually(t, "a new sensor after the others", func() bool {
		s := r.Snapshot().Sensors
		return len(s) == len(someSensors)+1 && s[len(s)-1] == added
	})

	f.setSensors(someSensors[:2]) // iCUE's collection changed: a notification, and the next answer has two
	f.send(packet(pktInvoke, notification(d)))
	eventually(t, "the list after the notification", func() bool { return len(r.Snapshot().Sensors) == 2 })

	getSensors := d.index(getSensorsSig)
	for _, fr := range f.sent() {
		switch fr.typ {
		case pktAddObject:
		case pktInvoke:
			dd := &decoder{b: fr.payload}
			dd.qstring()
			dd.i32()
			if i := dd.i32(); i != getSensors {
				t.Fatalf("the client invoked index %d; GetSensors() is %d", i, getSensors)
			}
		default:
			t.Fatalf("the client sent a packet of type %d", fr.typ)
		}
	}
}

// Every index moves, each to a number the others don't have, and no longer next to another: GetSensors() to
// method 6, sensorUpdated to signal 3, sendNotification to signal 5. The client asks again only when notified here.
func TestTheIndicesComeFromTheDefinitionByName(t *testing.T) {
	d := realDef()
	d.methods[6], d.methods[23] = d.methods[23], d.methods[6]
	d.signals = append([]string{"somethingNew()", "somethingElse(int)"}, d.signals...)
	d.signals = slices.Insert(d.signals, 4, "somethingBetween()")
	getSensors, updated, notified := d.index(getSensorsSig), d.index(sensorUpdatedSig), d.index("sendNotification(AuEventIdEnum::AuEventId,QVariant)")
	if getSensors != 6 || updated != 3 || notified != 5 {
		t.Fatalf("the test's definition: %d %d %d", getSensors, updated, notified)
	}
	f, conn := newFake(t, d, someSensors)
	dl := &dialer{}
	dl.add(f, conn)
	r := fast(newReader(dl.dial, nil))
	r.every = time.Hour
	start(t, r)
	eventually(t, "ok", func() bool { return r.Snapshot().Status == OK })
	if i := <-f.asked; i != getSensors {
		t.Fatalf("invoked %d, not %d", i, getSensors)
	}
	f.send(packet(pktInvoke, sensorUpdate(d, Sensor{pump.ID, pump.Name, "2500 RPM"})))
	eventually(t, "the push at sensorUpdated's new index", func() bool { return value(r, pump.ID) == "2500 RPM" })
	f.setSensors(someSensors[:2])
	f.send(packet(pktInvoke, notification(d)))
	eventually(t, "the list after a notification at its new index", func() bool { return len(r.Snapshot().Sensors) == 2 })
	if i := <-f.asked; i != getSensors {
		t.Fatalf("invoked %d after the notification, not %d", i, getSensors)
	}
}

// Qt 6 names each enum of the Qt namespace a definition uses between the class's enums and the gadgets.
func TestADefinitionUsingQtsEnumsIsRead(t *testing.T) {
	d := realDef()
	d.qtEnums = []string{"Qt::AlignmentFlag", "Qt::GlobalColor"}
	f, ok, err := parseInit(initPayload(objectName, d))
	if err != nil || !ok || f != (iface{getSensors: 23, sensorUpdated: 1, notification: 2}) {
		t.Fatalf("%+v %v %v", f, ok, err)
	}
}

func TestAnInterfaceThisAppDoesntKnowIsRefusedWithoutACall(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *fake)
		why    string
	}{
		{"another protocol", func(f *fake) { f.version = "QtRO 3.0" }, `its protocol is "QtRO 3.0"`},
		{"other properties", func(f *fake) { f.def.props = "id QString, value QString" }, `its sensor has the properties "id QString, value QString"`},
		{"GetSensors returns another type", func(f *fake) { f.def.methods[23][1] = "QVariantList" }, "it has no GetSensors() returning QVector<AuSdkSensor>"},
		{"no sensorUpdated", func(f *fake) { f.def.signals[1] = "sensorChanged(AuSdkSensor)" }, "it has no signal sensorUpdated(AuSdkSensor)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, conn := newFake(t, realDef(), someSensors)
			tc.change(f)
			dl := &dialer{}
			dl.add(f, conn)
			r := fast(newReader(dl.dial, nil))
			r.later = time.Hour
			start(t, r)
			eventually(t, "unsupported", func() bool { return r.Snapshot().Status == Unsupported })
			if s := r.Snapshot(); !strings.Contains(s.Detail, tc.why) || len(s.Sensors) != 0 {
				t.Fatalf("detail %q, %d sensors", s.Detail, len(s.Sensors))
			}
			for _, fr := range f.sent() {
				if fr.typ == pktInvoke {
					t.Fatal("it invoked a method")
				}
			}
		})
	}
}

func TestNoAnswerIsStaleWithTheSensorsKept(t *testing.T) {
	f, conn := newFake(t, realDef(), someSensors)
	dl := &dialer{}
	dl.add(f, conn)
	r := fast(newReader(dl.dial, nil))
	r.retry = 300 * time.Millisecond
	start(t, r)
	eventually(t, "ok", func() bool { return r.Snapshot().Status == OK })
	f.mu.Lock()
	f.answer = false
	f.mu.Unlock()
	eventually(t, "stale", func() bool { s := r.Snapshot(); return s.Status == Stale && len(s.Sensors) == len(someSensors) })
	eventually(t, "not running once the pipe is gone", func() bool {
		s := r.Snapshot()
		return s.Status == NotRunning && len(s.Sensors) == 0 && s.Detail == ""
	})
}

// An iCUE that stops reading its pipe holds the client's next GetSensors: the write's deadline is stale too.
func TestAPipeICUEStopsReadingIsStale(t *testing.T) {
	f, conn := newFake(t, realDef(), someSensors)
	f.hang = make(chan struct{})
	t.Cleanup(func() { close(f.hang) })
	dl := &dialer{}
	dl.add(f, conn)
	r := fast(newReader(dl.dial, nil))
	r.retry = time.Hour
	start(t, r)
	eventually(t, "stale", func() bool { s := r.Snapshot(); return s.Status == Stale && len(s.Sensors) == len(someSensors) })
	if s := r.Snapshot(); s.Detail != "" {
		t.Fatalf("detail %q", s.Detail)
	}
}

// Whatever text the server sends, a reason stays one short line: the log and the page show it.
func TestAReasonKeepsTheServersTextShortAndOnOneLine(t *testing.T) {
	for name, change := range map[string]func(f *fake){
		"properties": func(f *fake) {
			f.def.props = "id QString, name QString, value\n2026/12/11 10:00:00 iCUE: forged\nQString"
		},
		"protocol": func(f *fake) { f.version = strings.Repeat("\x01", 100_000) },
	} {
		t.Run(name, func(t *testing.T) {
			f, conn := newFake(t, realDef(), someSensors)
			change(f)
			dl := &dialer{}
			dl.add(f, conn)
			r := fast(newReader(dl.dial, nil))
			r.later = time.Hour
			start(t, r)
			eventually(t, "unsupported", func() bool { return r.Snapshot().Status == Unsupported })
			s := r.Snapshot()
			if strings.ContainsAny(s.Detail, "\n\r\x01") || len(s.Detail) > 4*maxPeerText+100 {
				t.Fatalf("detail of %d bytes: %q", len(s.Detail), s.Detail)
			}
		})
	}
	if got := peer("a" + strings.Repeat("é", 40)); got != `"a`+strings.Repeat("é", 31)+`"…` {
		t.Fatalf("cut %q", got) // between two runes, never inside one
	}
	if got := peer("short"); got != `"short"` {
		t.Fatalf("%q", got)
	}
	r := newReader(nil, nil)
	r.fail(NotRunning, strings.Repeat("é", maxDetail))
	if d := r.Snapshot().Detail; len(d) > maxDetail || !strings.HasSuffix(d, "é…") {
		t.Fatalf("a reason of %d bytes", len(d))
	}
}

func TestAClosedPipeIsNotRunningAndTheReaderConnectsAgain(t *testing.T) {
	f1, c1 := newFake(t, realDef(), someSensors)
	f2, c2 := newFake(t, realDef(), someSensors[:1])
	dl := &dialer{}
	dl.add(f1, c1)
	r := fast(newReader(dl.dial, nil))
	r.retry = 200 * time.Millisecond
	start(t, r)
	eventually(t, "ok", func() bool { return r.Snapshot().Status == OK })
	dl.add(f2, c2)
	f1.conn.Close() // iCUE quits
	eventually(t, "not running", func() bool { s := r.Snapshot(); return s.Status == NotRunning && len(s.Sensors) == 0 })
	eventually(t, "ok again", func() bool { s := r.Snapshot(); return s.Status == OK && len(s.Sensors) == 1 })
}

func TestAPipeWithoutTheObjectSaysSo(t *testing.T) {
	f, conn := newFake(t, realDef(), someSensors)
	f.objects = []string{"SomethingElse"}
	dl := &dialer{}
	dl.add(f, conn)
	r := fast(newReader(dl.dial, nil))
	start(t, r)
	eventually(t, "said", func() bool {
		s := r.Snapshot()
		return s.Status == NotRunning && s.Detail == errNotOffered.Error()
	})
}

func TestNotRunningWhenThereIsNoPipe(t *testing.T) {
	dl := &dialer{}
	r := fast(newReader(dl.dial, nil))
	start(t, r)
	eventually(t, "tried twice", func() bool { dl.mu.Lock(); defer dl.mu.Unlock(); return dl.dials >= 2 })
	if s := r.Snapshot(); s.Status != NotRunning || s.Detail != "" {
		t.Fatalf("%+v", s)
	}
}

func TestReadFrameRefusesAnOversizedOrEmptyPacket(t *testing.T) {
	for _, n := range []uint32{0, 1, maxFrame + 1, 0xFFFFFFFF} {
		b := []byte{byte(n), byte(n >> 8), byte(n >> 16), byte(n >> 24)}
		var u unsupported
		if _, err := readFrame(strings.NewReader(string(b))); !errors.As(err, &u) {
			t.Fatalf("%d bytes: %v", n, err)
		}
	}
	if _, err := readFrame(strings.NewReader("\x04\x00\x00\x00\x01\x00")); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a cut packet: %v", err)
	}
}

func TestAReplyHoldsWhatTheFakeSent(t *testing.T) {
	serial, list, ours, err := parseReply(replyPayload(objectName, 7, someSensors))
	if err != nil || !ours || serial != 7 || !slices.Equal(list, someSensors) {
		t.Fatalf("serial %d, ours %v, err %v, %v", serial, ours, err, list)
	}
	if _, _, ours, err := parseReply(replyPayload("Other", 7, someSensors)); ours || err != nil {
		t.Fatalf("another object's reply: ours %v, err %v", ours, err)
	}
	e := &enc{} // an answer of another type is refused by name, not as a packet that ends early
	e.qstring(objectName)
	e.u32(7)
	e.variantUser("QVariantList")
	e.u32(0)
	if _, _, _, err := parseReply(e.b); err == nil || !strings.Contains(err.Error(), `GetSensors answered with 65536 "QVariantList"`) {
		t.Fatalf("another type: %v", err)
	}
	many := make([]Sensor, maxSensors+1)
	for i := range many {
		many[i] = Sensor{fmt.Sprint(i), "n", "1 V"}
	}
	if _, _, _, err := parseReply(replyPayload(objectName, 7, many)); err == nil || !strings.Contains(err.Error(), "1025 sensors") {
		t.Fatalf("too many: %v", err)
	}
	b := replyPayload(objectName, 7, someSensors)
	for n := range len(b) { // every cut is refused, never a panic
		if _, _, _, err := parseReply(b[:n]); err == nil {
			t.Fatalf("cut at %d: no error", n)
		}
	}
}

func TestControlCharactersLeaveNamesAndValues(t *testing.T) {
	s, err := clean(Sensor{"id", "Fan\x00 #1\x1b", "36\t°C"})
	if err != nil || s.Name != "Fan #1" || s.Value != "36°C" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := clean(Sensor{"", "x", "1"}); err == nil {
		t.Fatal("an empty id")
	}
	if _, err := clean(Sensor{"id", strings.Repeat("x", maxNameLen+1), "1"}); err == nil {
		t.Fatal("a name too long")
	}
}

func TestValue(t *testing.T) {
	for _, tc := range []struct {
		in   string
		v    float64
		unit string
		ok   bool
	}{
		{"36 °C", 36, "°C", true},
		{"1800.1 MHz", 1800.1, "MHz", true},
		{"2476 RPM", 2476, "RPM", true},
		{"1.15 V", 1.15, "V", true},
		{"18.0 clocks", 18, "clocks", true},
		{"0 %", 0, "%", true},
		{"-1 ", 0, "", false},
		{"-1 FPS", 0, "FPS", false},
		{"NaN °C", 0, "°C", false},
		{"Inf RPM", 0, "RPM", false},
		{"1,5 V", 0, "V", false},
		{"", 0, "", false},
	} {
		v, unit, ok := Value(tc.in)
		if v != tc.v || unit != tc.unit || ok != tc.ok {
			t.Errorf("%q: %v %q %v", tc.in, v, unit, ok)
		}
	}
}

func TestGroup(t *testing.T) {
	for id, want := range map[string]string{
		coolant.ID: "iCUE: LINK System Hub",
		"vid<6940>pid<3136>serial<X>senstype<fan>": "iCUE: Corsair device 0C40",
		cpuLoad.ID: "iCUE: CPU",
		"vid<1b1c>pid<000007>serial<0>index<0>senstype<Load>sensindex<0>": "iCUE: GPU",
		"vid<1b1c>pid<000099>serial<0>":                                   "iCUE: other",
		"something else":                                                  "iCUE: other",
		"vid<6940>pid<99999999>":                                          "iCUE: other",
	} {
		if got := Group(id); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}

func TestSnapshotIsACopy(t *testing.T) {
	r := newReader(nil, nil)
	r.replace([]Sensor{coolant})
	s := r.Snapshot()
	s.Sensors[0].Value = "99 °C"
	if r.Snapshot().Sensors[0].Value != coolant.Value {
		t.Fatal("the snapshot shares the reader's list")
	}
}

// FuzzPackets: whatever arrives on the pipe, the parsers return an error rather than panic.
func FuzzPackets(f *testing.F) {
	d := realDef()
	f.Add(initPayload(objectName, d))
	f.Add(replyPayload(objectName, 1, someSensors))
	f.Add(sensorUpdate(d, coolant))
	f.Add(notification(d))
	f.Fuzz(func(t *testing.T, b []byte) {
		parseHandshake(b)
		offers(b)
		api, _, _ := parseInit(b)
		parseReply(b)
		parseSignal(b, api)
		readFrame(strings.NewReader(string(b)))
	})
}
