// Package envconf reads typed settings from environment variables and
// collects every parse error, so a bad deployment reports all of its
// mistakes at once.
package envconf

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Lookup returns the value of an environment variable and whether it is set.
// os.LookupEnv satisfies it.
type Lookup func(key string) (string, bool)

// Reader reads settings through a Lookup and records the errors.
type Reader struct {
	lookup Lookup
	errs   []error
}

// New returns a Reader over lookup.
func New(lookup Lookup) *Reader {
	return &Reader{lookup: lookup}
}

// Err joins every error recorded so far, or returns nil.
func (r *Reader) Err() error {
	return errors.Join(r.errs...)
}

// Fail records an error about key.
func (r *Reader) Fail(key string, format string, args ...any) {
	r.errs = append(r.errs, fmt.Errorf("%s: %s", key, fmt.Sprintf(format, args...)))
}

// Raw returns the trimmed value of key, or "" when it is unset or blank.
func (r *Reader) Raw(key string) string {
	value, ok := r.lookup(key)
	if !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

// String returns the value of key, or def when it is unset or blank.
func (r *Reader) String(key, def string) string {
	if value := r.Raw(key); value != "" {
		return value
	}
	return def
}

// Bool returns the value of key as a boolean, or def.
func (r *Reader) Bool(key string, def bool) bool {
	value := r.Raw(key)
	if value == "" {
		return def
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		r.Fail(key, "%q is not a boolean", value)
		return def
	}
	return parsed
}

// Int returns the value of key as an integer, or def.
func (r *Reader) Int(key string, def int) int {
	value := r.Raw(key)
	if value == "" {
		return def
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		r.Fail(key, "%q is not an integer", value)
		return def
	}
	return parsed
}

// Float returns the value of key as a float in [min, max], or def.
func (r *Reader) Float(key string, def, min, max float64) float64 {
	value := r.Raw(key)
	if value == "" {
		return def
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		r.Fail(key, "%q is not a number", value)
		return def
	}
	if parsed < min || parsed > max {
		r.Fail(key, "%v is outside %v to %v", parsed, min, max)
		return def
	}
	return parsed
}

// Duration returns the value of key as a positive Go duration, or def.
func (r *Reader) Duration(key string, def time.Duration) time.Duration {
	value := r.Raw(key)
	if value == "" {
		return def
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		r.Fail(key, "%q is not a duration such as 30s or 5m", value)
		return def
	}
	if parsed <= 0 {
		r.Fail(key, "%q must be positive", value)
		return def
	}
	return parsed
}
