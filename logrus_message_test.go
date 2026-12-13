package logredis

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
)

var testTime = time.Date(2026, 12, 13, 10, 30, 0, 123, time.FixedZone("CET", 3600))

func testEntry(msg string, fields logrus.Fields) *logrus.Entry {
	return &logrus.Entry{
		Logger:  logrus.New(),
		Data:    fields,
		Time:    testTime,
		Level:   logrus.WarnLevel,
		Message: msg,
	}
}

// decode marshals the hook's message for entry and decodes it back, so tests
// compare what actually goes to Redis.
func decode(t *testing.T, format string, entry *logrus.Entry) map[string]interface{} {
	t.Helper()
	hook := &RedisHook{LogstashFormat: format, AppName: "app", Hostname: "host"}
	js, err := hook.marshalMessage(entry, encodeValue)
	if err != nil {
		t.Fatalf("marshalMessage(%q): %v", format, err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(js, &got); err != nil {
		t.Fatalf("unmarshal %s: %v", js, err)
	}
	return got
}

func TestMessageFormats(t *testing.T) {
	const ts = "2026-12-13T09:30:00.000000123Z"

	tests := []struct {
		name   string
		format string
		fields logrus.Fields
		want   map[string]interface{}
	}{
		{
			name:   "v0 layout",
			format: "v0",
			fields: logrus.Fields{"animal": "walrus", "count": 3},
			want: map[string]interface{}{
				"@timestamp":   ts,
				"@source_host": "host",
				"@message":     "hello",
				"@fields": map[string]interface{}{
					"level":       "warning",
					"application": "app",
					"animal":      "walrus",
					"count":       float64(3),
				},
			},
		},
		{
			name:   "v1 layout",
			format: "v1",
			fields: logrus.Fields{"animal": "walrus"},
			want: map[string]interface{}{
				"@timestamp":  ts,
				"host":        "host",
				"message":     "hello",
				"level":       "warning",
				"application": "app",
				"animal":      "walrus",
			},
		},
		{
			name:   "access layout",
			format: "access",
			fields: logrus.Fields{"verb": "GET", "response": 200},
			want: map[string]interface{}{
				"message":      "hello",
				"@source_host": "host",
				"@fields": map[string]interface{}{
					"application": "app",
					"verb":        "GET",
					"response":    float64(200),
				},
			},
		},
		{
			name:   "v1 error field keeps its message",
			format: "v1",
			fields: logrus.Fields{logrus.ErrorKey: errors.New("disk full")},
			want: map[string]interface{}{
				"@timestamp":  ts,
				"host":        "host",
				"message":     "hello",
				"level":       "warning",
				"application": "app",
				"error":       "disk full",
			},
		},
		{
			name:   "v0 error field keeps its message",
			format: "v0",
			fields: logrus.Fields{logrus.ErrorKey: errors.New("disk full")},
			want: map[string]interface{}{
				"@timestamp":   ts,
				"@source_host": "host",
				"@message":     "hello",
				"@fields": map[string]interface{}{
					"level":       "warning",
					"application": "app",
					"error":       "disk full",
				},
			},
		},
		{
			name:   "v1 clashing fields do not overwrite reserved keys",
			format: "v1",
			fields: logrus.Fields{"level": "fake", "message": "fake", "host": "fake", "@timestamp": "fake", "application": "fake"},
			want: map[string]interface{}{
				"@timestamp":         ts,
				"host":               "host",
				"message":            "hello",
				"level":              "warning",
				"application":        "app",
				"fields.level":       "fake",
				"fields.message":     "fake",
				"fields.host":        "fake",
				"fields.@timestamp":  "fake",
				"fields.application": "fake",
			},
		},
		{
			name:   "v0 clashing fields do not overwrite reserved keys",
			format: "v0",
			fields: logrus.Fields{"level": "fake", "application": "fake"},
			want: map[string]interface{}{
				"@timestamp":   ts,
				"@source_host": "host",
				"@message":     "hello",
				"@fields": map[string]interface{}{
					"level":              "warning",
					"application":        "app",
					"fields.level":       "fake",
					"fields.application": "fake",
				},
			},
		},
		{
			name:   "access clashing application field",
			format: "access",
			fields: logrus.Fields{"application": "fake"},
			want: map[string]interface{}{
				"message":      "hello",
				"@source_host": "host",
				"@fields": map[string]interface{}{
					"application":        "app",
					"fields.application": "fake",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := decode(t, tt.format, testEntry("hello", tt.fields))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %#v\nwant %#v", got, tt.want)
			}
		})
	}
}

func TestUnsupportedFieldFallsBackToText(t *testing.T) {
	hook := &RedisHook{LogstashFormat: "v1", AppName: "app", Hostname: "host"}
	entry := testEntry("hello", logrus.Fields{"ch": make(chan int), "ok": "yes"})

	if _, err := hook.marshalMessage(entry, encodeValue); err == nil {
		t.Fatal("expected plain encoding to fail on a channel field")
	}

	js, err := hook.marshalMessage(entry, encodeValueSafe)
	if err != nil {
		t.Fatalf("safe encoding failed: %v", err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(js, &got); err != nil {
		t.Fatal(err)
	}
	if got["ok"] != "yes" || got["message"] != "hello" {
		t.Errorf("other fields lost: %s", js)
	}
	if s, ok := got["ch"].(string); !ok || !strings.HasPrefix(s, "0x") {
		t.Errorf("channel field not sent as text: %s", js)
	}
}

func TestUnknownFormatIsAnError(t *testing.T) {
	hook := &RedisHook{LogstashFormat: "bogus"}
	if js, err := hook.marshalMessage(testEntry("hello", nil), encodeValue); err == nil {
		t.Fatalf("expected an error, got message %s", js)
	}
}
