package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
)

// MaxSecretLen is the most bytes of the MQTT login and of its password, as on the board (reflbo §12).
const MaxSecretLen = 127

// HomeAssistant is how the app publishes its readings to Home Assistant through an MQTT broker (spec §6a).
type HomeAssistant struct {
	Enabled   bool   `json:"enabled"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Username  string `json:"username"`
	Password  string `json:"password,omitempty"` // SealPassword's output, never the plain one
	Prefix    string `json:"prefix"`
	IntervalS int    `json:"interval_s"`
	Problem   string `json:"-"` // why the saved section couldn't be used, so HA is off; never saved
}

// DefaultHA is the section of a first start, and of a file an older version wrote.
func DefaultHA() HomeAssistant {
	return HomeAssistant{Port: 1883, Prefix: "homeassistant", IntervalS: 5}
}

var prefixRule = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// CheckHA names the first thing wrong with the section, in the page's words; nil while HA is off.
func CheckHA(h HomeAssistant) error {
	if !h.Enabled {
		return nil
	}
	_, _, splitErr := net.SplitHostPort(h.Host)
	switch {
	case strings.TrimSpace(h.Host) == "":
		return errors.New("the broker's address is needed")
	case strings.ContainsAny(h.Host, " \t\r\n\v\f/") || len(h.Host) > 253 || splitErr == nil:
		return errors.New("the broker's address is a host name or an IP address, without a port")
	case h.Port < 1 || h.Port > 65535:
		return errors.New("the broker port is 1-65535")
	case h.IntervalS < 1 || h.IntervalS > 300:
		return errors.New("the interval is 1-300 s")
	case !prefixRule.MatchString(h.Prefix):
		return errors.New("the discovery prefix is letters, digits, _ and -")
	case len(h.Username) > MaxSecretLen:
		return fmt.Errorf("the login is at most %d bytes", MaxSecretLen)
	}
	return nil
}

// UnmarshalJSON never fails, so a bad section can't cost the owner the token and the readings: it keeps what
// it can, switches HA off and says why in Problem. It starts from what h holds (Load sets DefaultHA first).
func (h *HomeAssistant) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	reason := ""
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		reason = "not an object"
	} else {
		fields := []struct {
			name string
			to   any
		}{
			{"enabled", &h.Enabled}, {"host", &h.Host}, {"port", &h.Port}, {"username", &h.Username},
			{"password", &h.Password}, {"prefix", &h.Prefix}, {"interval_s", &h.IntervalS},
		}
		for _, f := range fields {
			raw, ok := keys[f.name]
			if !ok {
				continue
			}
			if err := decodeKeeping(raw, f.to); err != nil && reason == "" {
				reason = f.name
			}
		}
		if reason == "" {
			if err := CheckHA(*h); err != nil {
				reason = err.Error()
			}
		}
	}
	if reason != "" {
		h.Enabled = false
		h.Problem = fmt.Sprintf("config.json's Home Assistant settings can't be used (%s); check them and switch it on again", reason)
	}
	return nil
}

// decodeKeeping decodes raw into to, which keeps its value when raw doesn't fit.
func decodeKeeping(raw json.RawMessage, to any) error {
	switch p := to.(type) {
	case *bool:
		v := *p
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		*p = v
	case *string:
		v := *p
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		*p = v
	case *int:
		v := *p
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		*p = v
	}
	return nil
}
