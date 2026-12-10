package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHASettingsDefaultAndRoundTrip(t *testing.T) {
	if Default().HA != DefaultHA() || DefaultHA() != (HomeAssistant{Port: 1883, Prefix: "homeassistant", IntervalS: 5}) {
		t.Fatalf("defaults: %+v", Default().HA)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	c := good()
	c.HA = HomeAssistant{Enabled: true, Host: "192.168.1.10", Port: 1883, Username: "reflbo-stats", Password: "c2VhbGVk",
		Prefix: "homeassistant", IntervalS: 5}
	if err := Save(path, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.HA != c.HA || got.HA.Problem != "" {
		t.Fatalf("round trip: %+v, want %+v", got.HA, c.HA)
	}
}

// writeWithSection writes good() with its home_assistant key replaced by raw, or deleted when raw is "".
func writeWithSection(t *testing.T, c Config, raw string) string {
	t.Helper()
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if raw == "" {
		delete(m, "home_assistant")
	} else {
		m["home_assistant"] = json.RawMessage(raw)
	}
	data, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAFileWithoutTheSectionGetsTheDefaults(t *testing.T) {
	path := writeWithSection(t, good(), "")
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.HA != DefaultHA() {
		t.Fatalf("HA: %+v", got.HA)
	}
}

func TestAnUnusableSectionSwitchesHAOffAndKeepsTheToken(t *testing.T) {
	c := good()
	for i, section := range []string{
		`5`,
		`{"enabled":true,"host":"broker","port":"x","prefix":"homeassistant","interval_s":5}`,
		`{"enabled":true,"host":"","port":1883,"prefix":"homeassistant","interval_s":5}`,
		`{"enabled":true,"host":"broker","port":1883,"prefix":"homeassistant","interval_s":0}`,
	} {
		got, err := Load(writeWithSection(t, c, section))
		if err != nil {
			t.Fatalf("%s: %v", section, err)
		}
		if got.Token != c.Token {
			t.Fatalf("%s: the token is %q, not the file's", section, got.Token)
		}
		if got.HA.Enabled || !strings.HasPrefix(got.HA.Problem, "config.json's Home Assistant settings can't be used (") {
			t.Fatalf("%s: %+v", section, got.HA)
		}
		if i == 1 && (got.HA.Host != "broker" || got.HA.Port != 1883 || !strings.Contains(got.HA.Problem, "(port)")) {
			t.Fatalf("%s: %+v", section, got.HA)
		}
	}
}

func TestCheckHA(t *testing.T) {
	ok := HomeAssistant{Enabled: true, Host: "192.168.1.10", Port: 1883, Prefix: "homeassistant", IntervalS: 5}
	if err := CheckHA(ok); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"fe80::1", "broker.lan"} {
		h := ok
		h.Host = host
		if err := CheckHA(h); err != nil {
			t.Fatalf("%s: %v", host, err)
		}
	}
	const noPort = "the broker's address is a host name or an IP address, without a port"
	cases := []struct {
		edit func(*HomeAssistant)
		want string
	}{
		{func(h *HomeAssistant) { h.Host = "  " }, "the broker's address is needed"},
		{func(h *HomeAssistant) { h.Host = "192.168.1.10:1883" }, noPort},
		{func(h *HomeAssistant) { h.Host = "mqtt://broker" }, noPort},
		{func(h *HomeAssistant) { h.Host = "[fe80::1]:1883" }, noPort},
		{func(h *HomeAssistant) { h.Host = "a b" }, noPort},
		{func(h *HomeAssistant) { h.Host = strings.Repeat("a", 254) }, noPort},
		{func(h *HomeAssistant) { h.Port = 0 }, "the broker port is 1-65535"},
		{func(h *HomeAssistant) { h.Port = 65536 }, "the broker port is 1-65535"},
		{func(h *HomeAssistant) { h.IntervalS = 0 }, "the interval is 1-300 s"},
		{func(h *HomeAssistant) { h.IntervalS = 301 }, "the interval is 1-300 s"},
		{func(h *HomeAssistant) { h.Prefix = "" }, "the discovery prefix is letters, digits, _ and -"},
		{func(h *HomeAssistant) { h.Prefix = "home/assistant" }, "the discovery prefix is letters, digits, _ and -"},
		{func(h *HomeAssistant) { h.Username = strings.Repeat("u", 128) }, "the login is at most 127 bytes"},
	}
	for i, c := range cases {
		h := ok
		c.edit(&h)
		if err := CheckHA(h); err == nil || err.Error() != c.want {
			t.Fatalf("case %d (%+v): %v, want %q", i, h, err, c.want)
		}
	}
	if err := CheckHA(HomeAssistant{}); err != nil {
		t.Fatalf("off: %v", err)
	}
}

func TestASealedPasswordOpens(t *testing.T) {
	sealed, err := SealPassword("pässword")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := OpenPassword(sealed)
	if err != nil || plain != "pässword" {
		t.Fatalf("open: %q, %v", plain, err)
	}
	if s, err := SealPassword(""); s != "" || err != nil {
		t.Fatalf("seal empty: %q, %v", s, err)
	}
	if p, err := OpenPassword(""); p != "" || err != nil {
		t.Fatalf("open empty: %q, %v", p, err)
	}
}
