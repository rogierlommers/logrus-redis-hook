package logredis

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/garyburd/redigo/redis"
	"github.com/sirupsen/logrus"
)

// HookConfig stores configuration needed to setup the hook
type HookConfig struct {
	Key      string
	Format   string
	App      string
	Host     string
	Password string
	Hostname string
	Port     int
	DB       int
	TTL      int
}

// RedisHook to sends logs to Redis server
type RedisHook struct {
	RedisPool      *redis.Pool
	RedisHost      string
	RedisKey       string
	LogstashFormat string
	AppName        string
	Hostname       string
	RedisPort      int
	TTL            int
	DialOptions    []redis.DialOption
}

// NewHook creates a hook to be added to an instance of logger
func NewHook(config HookConfig, options ...redis.DialOption) (*RedisHook, error) {
	pool := newRedisConnectionPool(config.Host, config.Password, config.Port, config.DB, options...)

	if config.Format != "v0" && config.Format != "v1" && config.Format != "access" {
		return nil, fmt.Errorf("unknown message format")
	}

	// test if connection with REDIS can be established
	conn := pool.Get()
	defer conn.Close()

	// check connection
	_, err := conn.Do("PING")
	if err != nil {
		return nil, fmt.Errorf("unable to connect to REDIS: %s", err)
	}

	return &RedisHook{
		RedisHost:      config.Host,
		RedisPool:      pool,
		RedisKey:       config.Key,
		LogstashFormat: config.Format,
		AppName:        config.App,
		Hostname:       config.Hostname,
		TTL:            config.TTL,
		DialOptions:    options,
	}, nil

}

// Fire is called when a log event is fired.
func (hook *RedisHook) Fire(entry *logrus.Entry) error {
	// Marshal into json message
	js, err := hook.marshalMessage(entry, encodeValue)
	if err != nil {
		// A field holds a value JSON cannot encode (a channel, a func, a cycle...).
		// Rather than dropping the whole log line, send that value as text.
		js, err = hook.marshalMessage(entry, encodeValueSafe)
		if err != nil {
			return fmt.Errorf("error creating message for REDIS: %s", err)
		}
	}

	// get connection from pool
	conn := hook.RedisPool.Get()
	defer conn.Close()

	// send message
	_, err = conn.Do("RPUSH", hook.RedisKey, js)
	if err != nil {
		return fmt.Errorf("error sending message to REDIS: %s", err)
	}

	if hook.TTL != 0 {
		_, err = conn.Do("EXPIRE", hook.RedisKey, hook.TTL)
		if err != nil {
			return fmt.Errorf("error setting TTL to key: %s, %s", hook.RedisKey, err)
		}
	}

	return nil
}

// Levels returns the available logging levels.
func (hook *RedisHook) Levels() []logrus.Level {
	return []logrus.Level{
		logrus.TraceLevel,
		logrus.DebugLevel,
		logrus.InfoLevel,
		logrus.WarnLevel,
		logrus.ErrorLevel,
		logrus.FatalLevel,
		logrus.PanicLevel,
	}
}

func (hook *RedisHook) marshalMessage(entry *logrus.Entry, encode valueEncoder) ([]byte, error) {
	var msg map[string]interface{}

	switch hook.LogstashFormat {
	case "v0":
		msg = createV0Message(entry, hook.AppName, hook.Hostname, encode)
	case "v1":
		msg = createV1Message(entry, hook.AppName, hook.Hostname, encode)
	case "access":
		msg = createAccessLogMessage(entry, hook.AppName, hook.Hostname, encode)
	default:
		return nil, fmt.Errorf("unknown message format %q", hook.LogstashFormat)
	}

	return json.Marshal(msg)
}

// valueEncoder converts a field value from entry.Data into something
// json.Marshal will encode meaningfully.
type valueEncoder func(v interface{}) interface{}

// encodeValue turns errors into their message: most error types have no
// exported fields, so json.Marshal would otherwise encode them as {}.
func encodeValue(v interface{}) interface{} {
	if err, ok := v.(error); ok {
		return err.Error()
	}
	return v
}

// encodeValueSafe is like encodeValue, but also replaces any value JSON
// cannot encode with its fmt representation.
func encodeValueSafe(v interface{}) interface{} {
	v = encodeValue(v)
	if _, err := json.Marshal(v); err != nil {
		return fmt.Sprintf("%+v", v)
	}
	return v
}

// addFields copies entry.Data into dst. A field whose key is already set in
// dst (such as "level" or "message") is stored as "fields.<key>" instead of
// overwriting it, the same way logrus's JSONFormatter handles clashes.
func addFields(dst map[string]interface{}, data logrus.Fields, encode valueEncoder) {
	for k, v := range data {
		if _, clash := dst[k]; clash {
			k = "fields." + k
		}
		dst[k] = encode(v)
	}
}

func createV0Message(entry *logrus.Entry, appName, hostname string, encode valueEncoder) map[string]interface{} {
	m := make(map[string]interface{})
	m["@timestamp"] = entry.Time.UTC().Format(time.RFC3339Nano)
	m["@source_host"] = hostname
	m["@message"] = entry.Message

	fields := make(map[string]interface{})
	fields["level"] = entry.Level.String()
	fields["application"] = appName
	addFields(fields, entry.Data, encode)
	m["@fields"] = fields

	return m
}

func createV1Message(entry *logrus.Entry, appName, hostname string, encode valueEncoder) map[string]interface{} {
	m := make(map[string]interface{})
	m["@timestamp"] = entry.Time.UTC().Format(time.RFC3339Nano)
	m["host"] = hostname
	m["message"] = entry.Message
	m["level"] = entry.Level.String()
	m["application"] = appName
	addFields(m, entry.Data, encode)

	return m
}

func createAccessLogMessage(entry *logrus.Entry, appName, hostname string, encode valueEncoder) map[string]interface{} {
	m := make(map[string]interface{})
	m["message"] = entry.Message
	m["@source_host"] = hostname

	fields := make(map[string]interface{})
	fields["application"] = appName
	addFields(fields, entry.Data, encode)
	m["@fields"] = fields

	return m
}

func newRedisConnectionPool(server, password string, port int, db int, options ...redis.DialOption) *redis.Pool {
	hostPort := fmt.Sprintf("%s:%d", server, port)
	return &redis.Pool{
		MaxIdle:     3,
		IdleTimeout: 240 * time.Second,
		Dial: func() (redis.Conn, error) {
			dialOptions := append([]redis.DialOption{
				redis.DialDatabase(db),
				redis.DialPassword(password),
			}, options...)
			c, err := redis.Dial("tcp", hostPort, dialOptions...)
			if err != nil {
				return nil, err
			}
			return c, err
		},
		TestOnBorrow: func(c redis.Conn, t time.Time) error {
			_, err := c.Do("PING")
			return err
		},
	}
}
