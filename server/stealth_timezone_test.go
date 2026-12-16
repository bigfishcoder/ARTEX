package server

import (
	"reflect"
	"testing"
)

func TestValidStealthTimezone(t *testing.T) {
	valid := []string{"", "UTC", "America/New_York", "Asia/Shanghai", "Europe/Berlin"}
	for _, tz := range valid {
		if !ValidStealthTimezone(tz) {
			t.Errorf("ValidStealthTimezone(%q) = false, want true", tz)
		}
	}
	for _, tz := range []string{"Local", "Not/AZone", "America/New York"} {
		if ValidStealthTimezone(tz) {
			t.Errorf("ValidStealthTimezone(%q) = true, want false", tz)
		}
	}
}

func TestSetStealthBrowserTimezone(t *testing.T) {
	defer SetStealthBrowserTimezone("")
	SetStealthBrowserTimezone(" Europe/Berlin ")
	if got := stealthBrowserTimezoneValue(); got != "Europe/Berlin" {
		t.Fatalf("timezone = %q, want Europe/Berlin", got)
	}
	if env := browserTimezoneEnv(); !reflect.DeepEqual(env, []string{"TZ=Europe/Berlin"}) {
		t.Fatalf("browserTimezoneEnv() = %v", env)
	}
	SetStealthBrowserTimezone("Not/AZone")
	if got := stealthBrowserTimezoneValue(); got != "" {
		t.Fatalf("invalid timezone was kept: %q", got)
	}
	if env := browserTimezoneEnv(); env != nil {
		t.Fatalf("invalid timezone produced env %v", env)
	}
	SetStealthBrowserTimezone("America/New_York")
	SetStealthBrowserTimezone("")
	if env := browserTimezoneEnv(); env != nil {
		t.Fatalf("cleared timezone produced env %v", env)
	}
}

func TestWithEnvEntryCopies(t *testing.T) {
	orig := map[string]string{"A": "1"}
	got := withEnvEntry(orig, "TZ", "UTC")
	if got["TZ"] != "UTC" || got["A"] != "1" {
		t.Fatalf("withEnvEntry = %v", got)
	}
	if _, mutated := orig["TZ"]; mutated {
		t.Fatal("withEnvEntry mutated its input map")
	}
	if only := withEnvEntry(nil, "TZ", "UTC"); only["TZ"] != "UTC" {
		t.Fatalf("withEnvEntry(nil) = %v", only)
	}
}
