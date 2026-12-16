package server

import (
	"log"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/stealth"
)

const (
	settingStealthEnabled         = "stealth_enabled"
	settingStealthMinIntervalMs   = "stealth_min_interval_ms"
	settingStealthJitterMs        = "stealth_jitter_ms"
	settingStealthBrowserTimezone = "stealth_browser_timezone"

	defaultStealthMinIntervalMs = stealth.DefaultMinIntervalMs
	defaultStealthJitterMs      = stealth.DefaultJitterMs
	maxStealthDelayMs           = 60000
)

// stealthBrowserTimezone holds the IANA timezone exported as TZ to Playwright
// MCP processes. nil means the browser keeps the OS/container default.
var stealthBrowserTimezone atomic.Pointer[string]

// ValidStealthTimezone reports whether tz is an empty or loadable IANA name.
func ValidStealthTimezone(tz string) bool {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return true
	}
	if tz == "Local" || strings.ContainsAny(tz, " \t\n") {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}

// SetStealthBrowserTimezone pins the browser process timezone. Invalid or empty
// input clears it; the setting only reaches browsers launched afterwards.
func SetStealthBrowserTimezone(tz string) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		stealthBrowserTimezone.Store(nil)
		return
	}
	if !ValidStealthTimezone(tz) {
		log.Printf("[stealth] 忽略无效的浏览器时区 %q，浏览器保留系统默认时区", tz)
		stealthBrowserTimezone.Store(nil)
		return
	}
	stealthBrowserTimezone.Store(&tz)
}

// stealthBrowserTimezoneValue returns the configured browser timezone or "".
func stealthBrowserTimezoneValue() string {
	if p := stealthBrowserTimezone.Load(); p != nil {
		return *p
	}
	return ""
}

func stealthBrowserTimezoneFromSettings(pg *db.DB) string {
	if pg == nil {
		return ""
	}
	v, ok, err := pg.GetSetting(settingStealthBrowserTimezone)
	if err != nil || !ok {
		return ""
	}
	v = strings.TrimSpace(v)
	if !ValidStealthTimezone(v) {
		return ""
	}
	return v
}

func stealthIntSetting(pg *db.DB, key string, def int) int {
	if pg == nil {
		return def
	}
	v, ok, err := pg.GetSetting(key)
	if err != nil || !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 || n > maxStealthDelayMs {
		return def
	}
	return n
}

func stealthPolicyFromSettings(pg *db.DB) stealth.Policy {
	if pg == nil {
		return stealth.Policy{}
	}
	return stealth.Policy{
		Enabled:     pg.GetBool(settingStealthEnabled, false),
		MinInterval: time.Duration(stealthIntSetting(pg, settingStealthMinIntervalMs, defaultStealthMinIntervalMs)) * time.Millisecond,
		Jitter:      time.Duration(stealthIntSetting(pg, settingStealthJitterMs, defaultStealthJitterMs)) * time.Millisecond,
	}
}

func (s *Server) currentStealthPolicy() stealth.Policy {
	s.stealthMu.RLock()
	defer s.stealthMu.RUnlock()
	return s.stealthPolicy
}

func (s *Server) storeStealthPolicy(p stealth.Policy) {
	s.stealthMu.Lock()
	s.stealthPolicy = p
	s.stealthMu.Unlock()
}
