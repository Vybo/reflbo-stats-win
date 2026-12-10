package mqtt

import (
	"bufio"
	"bytes"
	"testing"
	"time"
)

func TestRemainingLength(t *testing.T) {
	for n, want := range map[int][]byte{
		0: {0x00}, 127: {0x7f}, 128: {0x80, 0x01}, 16383: {0xff, 0x7f}, 16384: {0x80, 0x80, 0x01},
		2097151: {0xff, 0xff, 0x7f}, 2097152: {0x80, 0x80, 0x80, 0x01}, 268435455: {0xff, 0xff, 0xff, 0x7f},
	} {
		if got := appendLength(nil, n); !bytes.Equal(got, want) {
			t.Fatalf("appendLength(%d) = % x, want % x", n, got, want)
		}
		got, err := readLength(bufio.NewReader(bytes.NewReader(want)))
		if err != nil || got != n {
			t.Fatalf("readLength(% x) = %d, %v; want %d", want, got, err, n)
		}
	}
	if _, err := readLength(bufio.NewReader(bytes.NewReader([]byte{0xff, 0xff, 0xff, 0xff, 0x01}))); err == nil {
		t.Fatal("a fifth length byte was accepted")
	}
}

// str is a string as MQTT sends it: its 2-byte length, then its bytes.
func str(s string) []byte { return append([]byte{byte(len(s) >> 8), byte(len(s))}, s...) }

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func TestTheConnectPacket(t *testing.T) {
	o := Options{ClientID: "reflbostats61c11b68", Username: "u", Password: "p", KeepAlive: 30 * time.Second,
		Will: &Message{Topic: "t", Payload: []byte("offline"), Retain: true}}
	body := cat(str("MQTT"), []byte{0x04, 0xEE, 0x00, 0x1E},
		str("reflbostats61c11b68"), str("t"), str("offline"), str("u"), str("p"))
	want := cat([]byte{0x10}, appendLength(nil, len(body)), body)
	if got := connectPacket(o); !bytes.Equal(got, want) {
		t.Fatalf("connect:\n got % x\nwant % x", got, want)
	}

	o2 := Options{ClientID: "c", Username: "u"}
	body = cat(str("MQTT"), []byte{0x04, 0x82, 0x00, 0x00}, str("c"), str("u"))
	if got := connectPacket(o2); !bytes.Equal(got, cat([]byte{0x10, byte(len(body))}, body)) {
		t.Fatalf("user without a password: % x", got)
	}

	o3 := o
	o3.Password = ""
	if got := connectPacket(o3); got[2+6+1] != 0xAE {
		t.Fatalf("user without a password, with a will: flags %#x", got[2+6+1])
	}
}

func TestThePublishPacket(t *testing.T) {
	got := publishPacket(Message{Topic: "a/b", Payload: []byte("x"), Retain: true}, 1, 7)
	want := []byte{0x33, 8, 0, 3, 'a', '/', 'b', 0, 7, 'x'}
	if !bytes.Equal(got, want) {
		t.Fatalf("QoS 1: % x, want % x", got, want)
	}
	got = publishPacket(Message{Topic: "a/b", Payload: []byte("x")}, 0, 0)
	want = []byte{0x30, 6, 0, 3, 'a', '/', 'b', 'x'}
	if !bytes.Equal(got, want) {
		t.Fatalf("QoS 0: % x, want % x", got, want)
	}
}
