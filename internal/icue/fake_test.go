package icue

import (
	"encoding/binary"
	"net"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"
)

// enc writes a QDataStream for the fake iCUE: little-endian, or big-endian inside a QSQ_ container.
type enc struct {
	b  []byte
	be bool
}

func (e *enc) u8(v uint8) { e.b = append(e.b, v) }

func (e *enc) u32(v uint32) {
	if e.be {
		e.b = binary.BigEndian.AppendUint32(e.b, v)
	} else {
		e.b = binary.LittleEndian.AppendUint32(e.b, v)
	}
}

func (e *enc) qstring(s string) {
	u := utf16.Encode([]rune(s))
	e.u32(uint32(2 * len(u)))
	for _, c := range u {
		if e.be {
			e.b = binary.BigEndian.AppendUint16(e.b, c)
		} else {
			e.b = binary.LittleEndian.AppendUint16(e.b, c)
		}
	}
}

func (e *enc) qbytes(s string) { e.u32(uint32(len(s))); e.b = append(e.b, s...) }

func (e *enc) cstr(s string) { e.qbytes(s + "\x00") } // a const char*, its NUL counted

func (e *enc) variantString(s string) { e.u32(typeString); e.u8(0); e.qstring(s) }

func (e *enc) variantUser(name string) { e.u32(typeUser); e.u8(0); e.cstr(name) }

func (e *enc) enum(name string, keys ...string) {
	e.qbytes(name)
	e.u8(0) // isFlag
	e.u8(1) // isScoped
	e.u32(4)
	e.u32(uint32(len(keys)))
	for i, k := range keys {
		e.qbytes(k)
		e.u32(uint32(i))
	}
}

func (e *enc) fields(s Sensor) {
	e.variantString(s.ID)
	e.variantString(s.Name)
	e.variantString(s.Value)
}

// def is the part of iCUE's definition the client reads.
type def struct {
	props   string   // the sensor gadget's, "id QString, name QString, value QString"
	qtEnums []string // the Qt namespace's enums it uses, "Qt::AlignmentFlag"; iCUE 5.51's uses none
	signals []string
	methods [][2]string // signature, return type
}

// iCUE 5.51's, as the live server sent it: its methods in order, GetSensors() at 23.
func realDef() def {
	d := def{props: "id QString, name QString, value QString", signals: []string{
		"displayActionModeChanged(AuSdkDisplayActionTypeEnum::AuSdkDisplayActionType)",
		"sensorUpdated(AuSdkSensor)",
		"sendNotification(AuEventIdEnum::AuEventId,QVariant)",
	}}
	for _, m := range []string{"GetActiveProfile()", "GetProfiles()", "GetProfile(QString)", "GetDeviceMemoryMode(QString)",
		"ActivateProfile(QString)", "GetLibraryActions()", "ActivateLibraryAction(QString,AuSdkActivationReasonEnum::AuSdkActivationReason)",
		"GetDisplayActions()", "ActivateDisplayAction(QString)", "GetDisplayMode(AuSdkDisplayActionTypeEnum::AuSdkDisplayActionType)",
		"GetLightingLinkEffects()", "ActivateLightingLinkEffect(AuSdkLightingLinkEffect)", "DeactivateLightingLinkEffect()",
		"notifyAppId(QString)", "notifyAppIdDisconnect(QString)", "GetActiveMural()", "GetMurals()", "ActivateMural(QString)",
		"DeactivateMural()", "GetMuralIcon(QString)", "GetCoolingDevices()", "GetCoolingPresets(QString)",
		"ActivateCoolingPreset(QString,QString)", "GetSensors()", "GetSensor(QString)"} {
		ret := "QVariant"
		if m == "GetSensors()" {
			ret = "QVector<AuSdkSensor>"
		}
		d.methods = append(d.methods, [2]string{m, ret})
	}
	return d
}

func (d def) index(sig string) int32 {
	for i, s := range d.signals {
		if s == sig {
			return int32(i)
		}
	}
	for i, m := range d.methods {
		if m[0] == sig {
			return int32(i)
		}
	}
	return -1
}

// initPayload is an InitDynamicPacket as Qt 6's serializeDefinition and serializeGadgets write it, properties and
// their values included.
func initPayload(object string, d def) []byte {
	e := &enc{}
	e.qstring(object)
	e.qstring("AutomationSdkIpc")
	e.u32(2) // the class's enums
	e.enum("AuEventId", "ProfileChanged", "SensorCollectionChanged")
	e.enum("AuSdkDisplayActionType", "None", "Screen")
	e.u32(uint32(len(d.qtEnums))) // the Qt namespace's, named only
	for _, n := range d.qtEnums {
		e.qbytes(n)
	}
	e.u32(3) // gadgets, an enum's holder among them
	e.qbytes("AuSdkActivationReasonEnum")
	e.u32(0)
	e.u32(1)
	e.enum("AuSdkActivationReason", "User", "Automation")
	e.qbytes("AuSdkProfile")
	e.u32(2)
	e.qbytes("id")
	e.qbytes("QString")
	e.qbytes("name")
	e.qbytes("QString")
	e.u32(0)
	e.qbytes(gadgetName)
	var props []string
	if d.props != "" {
		props = strings.Split(d.props, ", ")
	}
	e.u32(uint32(len(props)))
	for _, p := range props {
		name, typ, _ := strings.Cut(p, " ")
		e.qbytes(name)
		e.qbytes(typ)
	}
	e.u32(1)
	e.enum("AuSdkSensorKind", "Temperature", "Fan")
	e.u32(uint32(len(d.signals)))
	for _, s := range d.signals {
		e.qbytes(s)
		e.u32(1)
		e.qbytes("arg")
	}
	e.u32(uint32(len(d.methods)))
	for _, m := range d.methods {
		e.qbytes(m[0])
		e.qbytes(m[1])
		e.u32(0)
	}
	e.u32(1) // properties
	e.qbytes("serverVersion")
	e.qbytes("int")
	e.qbytes("serverVersionChanged(int)")
	e.u32(1) // their values
	e.u32(2)
	e.u8(0)
	e.u32(13)
	return e.b
}

// replyPayload is GetSensors' answer: a QSQ_ container whose blob is a big-endian stream.
func replyPayload(object string, serial int32, list []Sensor) []byte {
	in := &enc{be: true}
	in.cstr(gadgetName)
	in.u32(uint32(len(list)))
	for _, s := range list {
		in.fields(s)
	}
	e := &enc{}
	e.qstring(object)
	e.u32(uint32(serial))
	e.variantUser(containerType)
	e.cstr("QList<AuSdkSensor>")
	e.cstr(gadgetName)
	e.qbytes(string(in.b))
	return e.b
}

// signalPayload is an InvokePacket from iCUE: a signal and its arguments.
func signalPayload(index int32, args func(e *enc), argc uint32) []byte {
	e := &enc{}
	e.qstring(objectName)
	e.u32(0)
	e.u32(uint32(index))
	e.u32(argc)
	args(e)
	e.u32(0)          // serial
	e.u32(0xFFFFFFFF) // property index
	return e.b
}

func sensorUpdate(d def, s Sensor) []byte {
	return signalPayload(d.index(sensorUpdatedSig), func(e *enc) { e.variantUser(gadgetName); e.fields(s) }, 1)
}

func notification(d def) []byte {
	return signalPayload(d.index("sendNotification(AuEventIdEnum::AuEventId,QVariant)"), func(e *enc) {
		e.variantUser("AuEventIdEnum::AuEventId")
		e.u32(1)
		e.u32(typeString)
		e.u8(0)
		e.qstring("")
	}, 2)
}

func packet(typ uint16, payload []byte) []byte { return framed(typ, payload) }

// fake is iCUE's end of one connection: the handshake, the object list and, as asked, the definition and the
// sensors. It records what the client sent.
type fake struct {
	t       *testing.T
	conn    net.Conn
	def     def
	version string
	objects []string
	hang    chan struct{} // when set, the fake stops reading after its first answer, until it is closed

	mu      sync.Mutex
	answer  bool // answers GetSensors
	sensors []Sensor
	got     []frame // what the client sent
	asked   chan int32
}

func newFake(t *testing.T, d def, list []Sensor) (*fake, net.Conn) {
	server, client := net.Pipe()
	f := &fake{t: t, conn: server, def: d, version: protocolVersion, objects: []string{"SomethingElse", objectName},
		answer: true, sensors: list, asked: make(chan int32, 1024)}
	return f, client
}

// send writes to the client; an error is a client that has gone, which the test sees from the reader.
func (f *fake) send(b []byte) { f.conn.Write(b) }

func (f *fake) setSensors(list []Sensor) { f.mu.Lock(); f.sensors = list; f.mu.Unlock() }

func (f *fake) sent() []frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]frame(nil), f.got...)
}

// serve runs the connection until the client closes it.
func (f *fake) serve() {
	defer f.conn.Close()
	e := &enc{}
	e.qstring(f.version)
	f.send(packet(pktHandshake, e.b))
	e = &enc{}
	e.u32(uint32(len(f.objects)))
	for _, o := range f.objects {
		e.qstring(o)
		e.qstring(o)
		e.qbytes("120464ba8ff8637340e7291135b2154b1a54f4a6")
	}
	f.send(packet(pktObjectList, e.b))
	for {
		fr, err := readFrame(f.conn)
		if err != nil { // the client closed the pipe
			return
		}
		f.mu.Lock()
		f.got = append(f.got, fr)
		list, answer := f.sensors, f.answer
		f.mu.Unlock()
		switch fr.typ {
		case pktAddObject:
			f.send(packet(pktInitDynamic, initPayload("SomethingElse", def{})))
			f.send(packet(pktInitDynamic, initPayload(objectName, f.def)))
		case pktInvoke:
			d := &decoder{b: fr.payload}
			d.qstring()
			d.i32()
			index := d.i32()
			d.u32()
			serial := d.i32()
			select {
			case f.asked <- index:
			default:
			}
			if answer && index == f.def.index(getSensorsSig) {
				f.send(packet(pktInvokeReply, replyPayload(objectName, serial, list)))
				if f.hang != nil { // iCUE frozen: its end of the pipe stays open, and nothing reads it
					<-f.hang
					return
				}
			}
		}
	}
}
