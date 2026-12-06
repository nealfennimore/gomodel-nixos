package adaptive

import (
	"time"

	"github.com/enterpilot/gomodel/cmd/gomodel-routing/envconf"
)

// Environment variables from the public GoModel Pro documentation.
const (
	EnvEnabled           = "PRO_ROUTING_ENABLED"
	EnvObjective         = "PRO_ROUTING_OBJECTIVE"
	EnvMinWeightFraction = "PRO_ROUTING_MIN_WEIGHT_FRACTION"
	EnvCooldownBase      = "PRO_ROUTING_COOLDOWN_BASE"
	EnvCooldownMax       = "PRO_ROUTING_COOLDOWN_MAX"
	EnvWarmCacheWeight   = "PRO_ROUTING_WARM_CACHE_WEIGHT"
	EnvWarmCacheTTL      = "PRO_ROUTING_WARM_CACHE_TTL"
)

// Objective decides how price enters a target's weight.
type Objective string

// The three objectives.
const (
	ObjectiveLatency  Objective = "latency"
	ObjectiveCost     Objective = "cost"
	ObjectiveBalanced Objective = "balanced"
)

// Config is the adaptive selector configuration.
type Config struct {
	Enabled           bool
	Objective         Objective
	MinWeightFraction float64
	CooldownBase      time.Duration
	CooldownMax       time.Duration
	WarmCacheWeight   float64
	WarmCacheTTL      time.Duration

	// ObjectiveLocked is true when the environment sets the objective. The
	// admin switch then shows it but cannot change it.
	ObjectiveLocked bool
}

// DefaultConfig returns the documented defaults.
func DefaultConfig() Config {
	return Config{
		Enabled:           true,
		Objective:         ObjectiveBalanced,
		MinWeightFraction: 0.05,
		CooldownBase:      30 * time.Second,
		CooldownMax:       5 * time.Minute,
		WarmCacheWeight:   8,
		WarmCacheTTL:      10 * time.Minute,
	}
}

// ConfigFromEnv reads the configuration from environment variables.
func ConfigFromEnv(lookup envconf.Lookup) (Config, error) {
	r := envconf.New(lookup)
	def := DefaultConfig()
	cfg := Config{
		Enabled:           r.Bool(EnvEnabled, def.Enabled),
		Objective:         Objective(r.String(EnvObjective, string(def.Objective))),
		MinWeightFraction: r.Float(EnvMinWeightFraction, def.MinWeightFraction, 0, 0.5),
		CooldownBase:      r.Duration(EnvCooldownBase, def.CooldownBase),
		CooldownMax:       r.Duration(EnvCooldownMax, def.CooldownMax),
		WarmCacheWeight:   r.Float(EnvWarmCacheWeight, def.WarmCacheWeight, 1, 1000),
		WarmCacheTTL:      r.Duration(EnvWarmCacheTTL, def.WarmCacheTTL),
		ObjectiveLocked:   r.Raw(EnvObjective) != "",
	}
	if !cfg.Objective.Valid() {
		r.Fail(EnvObjective, "%q must be latency, cost, or balanced", cfg.Objective)
		cfg.Objective = def.Objective
	}
	if cfg.CooldownMax < cfg.CooldownBase {
		r.Fail(EnvCooldownMax, "%s is shorter than %s (%s)", cfg.CooldownMax, EnvCooldownBase, cfg.CooldownBase)
	}
	return cfg, r.Err()
}

// Valid reports whether o is one of the three objectives.
func (o Objective) Valid() bool {
	switch o {
	case ObjectiveLatency, ObjectiveCost, ObjectiveBalanced:
		return true
	}
	return false
}
