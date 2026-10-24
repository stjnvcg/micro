package envx

import (
	"testing"
	"time"
)

func TestString(t *testing.T) {
	t.Setenv("X_SET", "value")
	t.Setenv("X_EMPTY", "")
	if got := String("X_SET", "def"); got != "value" {
		t.Errorf("set: %q", got)
	}
	if got := String("X_EMPTY", "def"); got != "def" {
		t.Errorf("empty: %q", got)
	}
	if got := String("X_UNSET_FOR_SURE", "def"); got != "def" {
		t.Errorf("unset: %q", got)
	}
}

func TestBool(t *testing.T) {
	tests := []struct {
		val     string
		def     bool
		want    bool
		wantErr bool
	}{
		{"", true, true, false},
		{"", false, false, false},
		{"true", false, true, false},
		{"0", true, false, false},
		{"maybe", true, false, true},
	}
	for _, tt := range tests {
		t.Setenv("X_BOOL", tt.val)
		got, err := Bool("X_BOOL", tt.def)
		if (err != nil) != tt.wantErr || (err == nil && got != tt.want) {
			t.Errorf("Bool(%q, %v) = %v, %v; want %v (err %v)", tt.val, tt.def, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestPositiveDuration(t *testing.T) {
	tests := []struct {
		val     string
		want    time.Duration
		wantErr bool
	}{
		{"", time.Minute, false},
		{"30s", 30 * time.Second, false},
		{"0s", 0, true},
		{"-5m", 0, true},
		{"soon", 0, true},
	}
	for _, tt := range tests {
		t.Setenv("X_DUR", tt.val)
		got, err := PositiveDuration("X_DUR", time.Minute)
		if (err != nil) != tt.wantErr || (err == nil && got != tt.want) {
			t.Errorf("PositiveDuration(%q) = %v, %v; want %v (err %v)", tt.val, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestRequired(t *testing.T) {
	t.Setenv("X_REQ", "")
	if _, err := Required("X_REQ"); err == nil {
		t.Error("an empty value must be rejected")
	}
	t.Setenv("X_REQ", "v")
	if got, err := Required("X_REQ"); err != nil || got != "v" {
		t.Errorf("got %q, %v", got, err)
	}
}
