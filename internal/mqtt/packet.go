// Package mqtt is one MQTT 3.1.1 connection over TCP: CONNECT with a login and a will, PUBLISH at QoS 0 and 1,
// SUBSCRIBE at QoS 0, keep-alive and DISCONNECT. That is all Home Assistant's discovery needs (spec §6a.3).
package mqtt

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Packet types, the high nibble of a packet's first byte (MQTT 3.1.1 §2.2.1).
const (
	typeConnect    = 1
	typeConnack    = 2
	typePublish    = 3
	typePuback     = 4
	typeSubscribe  = 8
	typeSuback     = 9
	typePingreq    = 12
	typePingresp   = 13
	typeDisconnect = 14
)

const maxLength = 268435455 // the largest remaining length four bytes can say

// appendLength appends n as MQTT's remaining length: 7 bits a byte, low first, the top bit saying more follow.
func appendLength(b []byte, n int) []byte {
	for {
		d := byte(n % 128)
		n /= 128
		if n > 0 {
			d |= 0x80
		}
		b = append(b, d)
		if n == 0 {
			return b
		}
	}
}

// readLength reads a remaining length of one to four bytes.
func readLength(r io.ByteReader) (int, error) {
	n, mult := 0, 1
	for i := 0; i < 4; i++ {
		d, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		n += int(d&0x7f) * mult
		if d&0x80 == 0 {
			return n, nil
		}
		mult *= 128
	}
	return 0, errors.New("mqtt: a remaining length of more than four bytes")
}

func appendString(b []byte, s string) []byte {
	b = binary.BigEndian.AppendUint16(b, uint16(len(s)))
	return append(b, s...)
}

// packet puts the first byte and the remaining length in front of a body.
func packet(first byte, body []byte) []byte {
	return append(appendLength([]byte{first}, len(body)), body...)
}

// connectPacket is a CONNECT with a clean session (MQTT 3.1.1 §3.1).
func connectPacket(o Options) []byte {
	flags := byte(0x02) // clean session
	if o.Will != nil {
		flags |= 0x04 | 0x08 // a will, at QoS 1
		if o.Will.Retain {
			flags |= 0x20
		}
	}
	if o.Username != "" {
		flags |= 0x80
		if o.Password != "" {
			flags |= 0x40
		}
	}
	b := appendString(nil, "MQTT")
	b = append(b, 0x04, flags)
	b = binary.BigEndian.AppendUint16(b, uint16(o.KeepAlive.Seconds()))
	b = appendString(b, o.ClientID)
	if o.Will != nil {
		b = appendString(b, o.Will.Topic)
		b = appendString(b, string(o.Will.Payload))
	}
	if flags&0x80 != 0 {
		b = appendString(b, o.Username)
	}
	if flags&0x40 != 0 {
		b = appendString(b, o.Password)
	}
	return packet(typeConnect<<4, b)
}

// publishPacket is a PUBLISH; id is sent only at QoS 1.
func publishPacket(m Message, qos byte, id uint16) []byte {
	first := byte(typePublish<<4) | qos<<1
	if m.Retain {
		first |= 0x01
	}
	b := appendString(nil, m.Topic)
	if qos > 0 {
		b = binary.BigEndian.AppendUint16(b, id)
	}
	return packet(first, append(b, m.Payload...))
}

// subscribePacket asks for each filter at QoS 0.
func subscribePacket(id uint16, filters []string) []byte {
	b := binary.BigEndian.AppendUint16(nil, id)
	for _, f := range filters {
		b = append(appendString(b, f), 0)
	}
	return packet(typeSubscribe<<4|0x02, b)
}

func ackPacket(typ byte, id uint16) []byte {
	return packet(typ<<4, binary.BigEndian.AppendUint16(nil, id))
}

// readPacket reads one packet: its first byte and its body. A body over max bytes is an error.
func readPacket(r *bufio.Reader, max int) (byte, []byte, error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	n, err := readLength(r)
	if err != nil {
		return 0, nil, err
	}
	if n > max {
		return 0, nil, fmt.Errorf("mqtt: a packet of %d bytes, more than %d", n, max)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, err
	}
	return first, body, nil
}

var errMalformed = errors.New("mqtt: a malformed packet")

// parsePublish reads a PUBLISH's body.
func parsePublish(first byte, body []byte) (m Message, qos byte, id uint16, err error) {
	qos = first >> 1 & 0x03
	if qos > 1 || len(body) < 2 {
		return m, 0, 0, errMalformed
	}
	n := int(binary.BigEndian.Uint16(body))
	body = body[2:]
	if len(body) < n {
		return m, 0, 0, errMalformed
	}
	m.Topic, body = string(body[:n]), body[n:]
	if qos == 1 {
		if len(body) < 2 {
			return m, 0, 0, errMalformed
		}
		id, body = binary.BigEndian.Uint16(body), body[2:]
	}
	m.Payload = append([]byte(nil), body...)
	m.Retain = first&0x01 != 0
	return m, qos, id, nil
}
