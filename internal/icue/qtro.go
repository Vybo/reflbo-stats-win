// Package icue reads the sensors Corsair iCUE offers (spec §4a): through the Qt Remote Objects endpoint its Stream
// Deck plugin uses, the named pipe corsair_automation_sdk, with no Qt. This file is the protocol, in pure Go; the
// pipe itself is in pipe_windows.go. The only call it ever makes is GetSensors(): every other method of the object
// changes the PC (profiles, lighting, cooling), so the indices come from iCUE's own definition, by name, and a
// definition that doesn't match is refused.
package icue

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// QtRO 2.0's packet types (qremoteobjectpacket_p.h); the others are skipped.
const (
	pktHandshake   = 1
	pktInitDynamic = 3
	pktAddObject   = 4
	pktInvoke      = 6
	pktInvokeReply = 7
	pktObjectList  = 9
)

const (
	protocolVersion = "QtRO 2.0"
	objectName      = "AutomationSdkIpc"

	gadgetName       = "AuSdkSensor"
	getSensorsSig    = "GetSensors()"
	getSensorsReturn = "QVector<AuSdkSensor>"
	sensorUpdatedSig = "sensorUpdated(AuSdkSensor)"
	notificationSig  = "sendNotification(" // its parameters' types are iCUE's enums, named by their scope

	// QVariant's type ids as QDataStream writes them
	typeString = 10
	typeUser   = 65536

	containerType = "QRemoteObjectPackets::QSQ_" // a sequence, carried as a type of QtRO's own

	maxFrame     = 4 << 20 // iCUE's largest is about 11 KB for 45 sensors
	maxSensors   = 1024
	maxIDLen     = 512 // bytes, after decoding
	maxNameLen   = 256
	maxValueLen  = 64
	maxListCount = 1 << 16 // enums, keys, gadgets, signals, methods and parameters in a definition
	maxPeerText  = 64      // bytes of the server's own text in a reason the page and the log show
)

// Sensor is one of iCUE's readings as GetSensors gives it: its own id, the name the owner sees in iCUE, and the
// value as iCUE formats it, "36 °C".
type Sensor struct {
	ID, Name, Value string
}

// unsupported is a server that isn't the iCUE this package knows: another protocol, another definition, or a
// packet it can't read. The page names why.
type unsupported struct{ why string }

func (e unsupported) Error() string { return "this iCUE's interface is unknown to this app: " + e.why }

func refuse(format string, args ...any) error { return unsupported{fmt.Sprintf(format, args...)} }

// peer is text the server sent, as a reason shows it: cut to maxPeerText bytes and quoted, so that whatever is on
// the pipe stays one short line in the log and on the page.
func peer(s string) string {
	if len(s) <= maxPeerText {
		return strconv.Quote(s)
	}
	n := maxPeerText
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strconv.Quote(s[:n]) + "…"
}

var errShort = refuse("a packet ends early")

// frame is one QtRO packet: its type and the payload after it.
type frame struct {
	typ     uint16
	payload []byte
}

// readFrame reads one packet: a little-endian u32 length of what follows, a u16 type, the payload.
func readFrame(r io.Reader) (frame, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return frame{}, err
	}
	n := binary.LittleEndian.Uint32(head[:])
	if n < 2 || n > maxFrame {
		return frame{}, refuse("a packet of %d bytes", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return frame{}, err
	}
	return frame{typ: binary.LittleEndian.Uint16(b), payload: b[2:]}, nil
}

// ---- encoding: only the two packets the client sends ----

func appendQString(b []byte, s string) []byte {
	u := utf16.Encode([]rune(s))
	b = binary.LittleEndian.AppendUint32(b, uint32(2*len(u)))
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return b
}

func framed(typ uint16, payload []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(2+len(payload)))
	b = binary.LittleEndian.AppendUint16(b, typ)
	return append(b, payload...)
}

// addObject asks for the object as a dynamic replica: the server answers with its definition.
func addObject() []byte {
	return framed(pktAddObject, append(appendQString(nil, objectName), 1))
}

// invoke calls a method with no arguments: call 0 (InvokeMetaMethod), the method's index, no arguments, the
// serial its reply carries, and property index -1.
func invoke(index, serial int32) []byte {
	b := appendQString(nil, objectName)
	for _, v := range []uint32{0, uint32(index), 0, uint32(serial), ^uint32(0)} {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return framed(pktInvoke, b)
}

// ---- decoding ----

// decoder reads a QDataStream: little-endian in QtRO's packets, big-endian inside a QSQ_ container. A read past
// the end sets err and gives zeros, so a parse checks err once at its end.
type decoder struct {
	b   []byte
	be  bool
	err error
}

func (d *decoder) take(n int) []byte {
	if d.err != nil { // the first error is the one that names what's wrong
		return nil
	}
	if n < 0 || n > len(d.b) {
		d.err = errShort
		return nil
	}
	v := d.b[:n]
	d.b = d.b[n:]
	return v
}

func (d *decoder) u8() uint8 {
	if b := d.take(1); b != nil {
		return b[0]
	}
	return 0
}

func (d *decoder) u32() uint32 {
	b := d.take(4)
	if b == nil {
		return 0
	}
	if d.be {
		return binary.BigEndian.Uint32(b)
	}
	return binary.LittleEndian.Uint32(b)
}

func (d *decoder) i32() int32 { return int32(d.u32()) }

// count reads a list's length, refused when the bytes left can't hold that many entries of at least min bytes.
func (d *decoder) count(min int) int {
	n := d.u32()
	if d.err == nil && (n > maxListCount || int(n)*min > len(d.b)) {
		d.err = refuse("a list of %d", n)
	}
	if d.err != nil {
		return 0
	}
	return int(n)
}

// qstring: a byte length, 0xFFFFFFFF for a null string, then UTF-16.
func (d *decoder) qstring() string {
	n := d.u32()
	if n == 0xFFFFFFFF || d.err != nil {
		return ""
	}
	if n%2 != 0 || n > uint32(len(d.b)) {
		d.err = errShort
		return ""
	}
	raw := d.take(int(n))
	u := make([]uint16, len(raw)/2)
	for i := range u {
		if d.be {
			u[i] = binary.BigEndian.Uint16(raw[2*i:])
		} else {
			u[i] = binary.LittleEndian.Uint16(raw[2*i:])
		}
	}
	return string(utf16.Decode(u))
}

// qbytes: a QByteArray, or a const char* with its NUL counted; the NULs at its end are dropped.
func (d *decoder) qbytes() string {
	n := d.u32()
	if n == 0xFFFFFFFF || d.err != nil {
		return ""
	}
	if n > uint32(len(d.b)) {
		d.err = errShort
		return ""
	}
	return strings.TrimRight(string(d.take(int(n))), "\x00")
}

func (d *decoder) skipEnum() {
	d.qbytes() // name
	d.take(2)  // isFlag, isScoped
	d.u32()    // size
	for range d.count(8) {
		d.qbytes() // key
		d.i32()    // value
	}
}

// variantHead reads a QVariant's type id, its null flag and, for a user type, its type name.
func (d *decoder) variantHead() (id uint32, name string) {
	id = d.u32()
	d.u8()
	if id == typeUser {
		name = d.qbytes()
	}
	return id, name
}

func (d *decoder) variantString() string {
	if id, name := d.variantHead(); d.err == nil && id != typeString {
		d.err = refuse("a value of type %d %s where a string should be", id, peer(name))
	}
	return d.qstring()
}

// gadgetFields reads a sensor's three properties, each a QVariant holding a string, in the definition's order.
func (d *decoder) gadgetFields() Sensor {
	var s Sensor
	s.ID, s.Name, s.Value = d.variantString(), d.variantString(), d.variantString()
	return s
}

// sensor reads one AuSdkSensor as a signal's argument carries it: a QVariant of the user type, then its fields.
func (d *decoder) sensor() Sensor {
	if id, name := d.variantHead(); d.err == nil && (id != typeUser || name != gadgetName) {
		d.err = refuse("a sensor sent as %d %s", id, peer(name))
	}
	return d.gadgetFields()
}

// sensors reads GetSensors' answer: a QSQ_ container naming the list's type and its element's, and a blob that is
// a big-endian stream of the element's name, a count, and each element's fields.
func (d *decoder) sensors() []Sensor {
	if id, name := d.variantHead(); d.err == nil && (id != typeUser || name != containerType) {
		d.err = refuse("GetSensors answered with %d %s", id, peer(name))
	}
	d.qbytes() // the sequence's own type, QList<AuSdkSensor>
	if elem := d.qbytes(); d.err == nil && elem != gadgetName {
		d.err = refuse("GetSensors answered with a list of %s", peer(elem))
	}
	n := d.u32()
	if d.err != nil {
		return nil
	}
	if n > uint32(len(d.b)) {
		d.err = errShort
		return nil
	}
	in := decoder{b: d.take(int(n)), be: true}
	if elem := in.qbytes(); in.err == nil && elem != gadgetName {
		in.err = refuse("GetSensors answered with a list of %s", peer(elem))
	}
	count := in.count(3 * 9) // three QVariants of at least 9 bytes each
	if count > maxSensors {
		in.err = refuse("%d sensors", count)
	}
	out := make([]Sensor, 0, count)
	for range count {
		out = append(out, in.gadgetFields())
	}
	if in.err != nil {
		d.err = in.err
		return nil
	}
	return out
}

// iface is what the client needs of iCUE's definition: the indices it calls and listens to.
type iface struct {
	getSensors    int32 // a method's index, the only one ever invoked
	sensorUpdated int32 // a signal's
	notification  int32 // a signal's; -1 when iCUE has none
}

// parseInit reads an InitDynamicPacket: the object's name, then its definition (Qt 6's qremoteobjectpacket.cpp,
// serializeDefinition and serializeGadgets): the type name, its enums, the Qt namespace's enums it uses (each only
// named, "Qt::AlignmentFlag"; iCUE 5.51 uses none), the gadgets with their properties and enums (iCUE's enums come
// as gadgets with no properties), the signals with their parameters' names, the methods with their return types
// and parameters' names. The properties and their values follow; they aren't needed. ok is false for another
// object's packet.
func parseInit(payload []byte) (f iface, ok bool, err error) {
	d := &decoder{b: payload}
	if name := d.qstring(); d.err != nil || name != objectName {
		return iface{}, false, d.err
	}
	d.qstring() // the type name
	for range d.count(14) {
		d.skipEnum()
	}
	for range d.count(4) {
		d.qbytes() // a Qt enum's scoped name
	}
	var props []string
	for range d.count(12) {
		name := d.qbytes()
		var these []string
		for range d.count(8) {
			these = append(these, d.qbytes()+" "+d.qbytes())
		}
		for range d.count(14) {
			d.skipEnum()
		}
		if name == gadgetName {
			props = these
		}
	}
	f = iface{getSensors: -1, sensorUpdated: -1, notification: -1}
	for i := range d.count(8) {
		sig := d.qbytes()
		for range d.count(4) {
			d.qbytes()
		}
		switch {
		case sig == sensorUpdatedSig:
			f.sensorUpdated = int32(i)
		case strings.HasPrefix(sig, notificationSig):
			f.notification = int32(i)
		}
	}
	for i := range d.count(12) {
		sig, ret := d.qbytes(), d.qbytes()
		for range d.count(4) {
			d.qbytes()
		}
		if sig == getSensorsSig && ret == getSensorsReturn {
			f.getSensors = int32(i)
		}
	}
	switch {
	case d.err != nil:
		return iface{}, true, d.err
	case strings.Join(props, ", ") != "id QString, name QString, value QString":
		return iface{}, true, refuse("its sensor has the properties %s", peer(strings.Join(props, ", ")))
	case f.getSensors < 0:
		return iface{}, true, refuse("it has no %s returning %s", getSensorsSig, getSensorsReturn)
	case f.sensorUpdated < 0:
		return iface{}, true, refuse("it has no signal %s", sensorUpdatedSig)
	}
	return f, true, nil
}

// parseHandshake checks QtRO's version.
func parseHandshake(payload []byte) error {
	d := &decoder{b: payload}
	v := d.qstring()
	if d.err != nil {
		return d.err
	}
	if v != protocolVersion {
		return refuse("its protocol is %s, not %q", peer(v), protocolVersion)
	}
	return nil
}

// offers says whether an ObjectList packet lists iCUE's object.
func offers(payload []byte) (bool, error) {
	d := &decoder{b: payload}
	found := false
	for range d.count(12) {
		name := d.qstring()
		d.qstring() // its type
		d.qbytes()  // its signature
		found = found || name == objectName
	}
	return found, d.err
}

// parseReply reads an InvokeReplyPacket to GetSensors: the object, the call's serial, the list. ok is false for
// another object's reply.
func parseReply(payload []byte) (serial int32, list []Sensor, ok bool, err error) {
	d := &decoder{b: payload}
	if name := d.qstring(); d.err != nil || name != objectName {
		return 0, nil, false, d.err
	}
	serial = d.i32()
	list = d.sensors()
	if d.err != nil {
		return 0, nil, true, d.err
	}
	for i := range list {
		if list[i], err = clean(list[i]); err != nil {
			return 0, nil, true, err
		}
	}
	return serial, list, true, nil
}

// signal is an InvokePacket from iCUE: a signal's index, and the sensor when it is sensorUpdated.
type signal struct {
	index  int32
	sensor Sensor
}

// parseSignal reads an InvokePacket: the object, the call, the signal's index, its arguments. Only
// sensorUpdated's argument is read; ok is false for another object's packet.
func parseSignal(payload []byte, f iface) (s signal, ok bool, err error) {
	d := &decoder{b: payload}
	if name := d.qstring(); d.err != nil || name != objectName {
		return signal{}, false, d.err
	}
	d.i32() // the call: a signal is InvokeMetaMethod
	s.index = d.i32()
	if d.err == nil && s.index == f.sensorUpdated {
		if n := d.u32(); d.err == nil && n != 1 {
			return signal{}, true, refuse("sensorUpdated with %d arguments", n)
		}
		s.sensor = d.sensor()
		if d.err == nil {
			s.sensor, d.err = clean(s.sensor)
		}
	}
	if d.err != nil {
		return signal{}, true, d.err
	}
	return s, true, nil
}

// clean checks a sensor's lengths and takes the control characters out of its name and value, which reach the
// page, the boards and Home Assistant.
func clean(s Sensor) (Sensor, error) {
	if s.ID == "" || len(s.ID) > maxIDLen || len(s.Name) > maxNameLen || len(s.Value) > maxValueLen {
		return Sensor{}, refuse("a sensor of %d, %d and %d bytes", len(s.ID), len(s.Name), len(s.Value))
	}
	drop := func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}
	s.Name = strings.Map(drop, s.Name)
	s.Value = strings.Map(drop, s.Value)
	return s, nil
}
