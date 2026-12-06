package smartroute

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/enterpilot/gomodel/cmd/gomodel-routing/envconf"
)

// Environment variables. The first four follow the public GoModel Pro
// documentation; the Kev variables are specific to this build.
const (
	EnvEnabled       = "PRO_SMART_ROUTING_ENABLED"
	EnvRoutes        = "PRO_SMART_ROUTING_ROUTES"
	EnvThreshold     = "PRO_SMART_ROUTING_THRESHOLD"
	EnvSessionTTL    = "PRO_SMART_ROUTING_SESSION_TTL"
	EnvKevModel      = "PRO_SMART_ROUTING_KEV_MODEL"
	EnvKevTimeout    = "PRO_SMART_ROUTING_KEV_TIMEOUT"
	EnvKevThreshold  = "PRO_SMART_ROUTING_KEV_THRESHOLD"
	EnvKevEnabled    = "PRO_SMART_ROUTING_KEV_ENABLED"
	DefaultKevModel  = "decision_virtual_model"
	defaultThreshold = 4
)

// Route maps one requested alias to its two tier models.
type Route struct {
	Easy string `json:"easy"`
	Hard string `json:"hard"`
}

// Config is the smart tier routing configuration.
type Config struct {
	Enabled    bool
	Routes     map[string]Route
	Threshold  int
	SessionTTL time.Duration
	// KevModel is the decision model asked about each routed request. Empty
	// (or "off") disables Kev; the deterministic score then decides alone.
	KevModel string
	// KevTimeout bounds one Kev call.
	KevTimeout time.Duration
	// KevThreshold is the Kev probability at or above which the request
	// goes to the hard tier.
	KevThreshold float64
	// KevEnabled turns the Kev call on or off while KevModel stays set. The
	// admin switch changes it at run time.
	KevEnabled bool

	// EnabledLocked and KevLocked are true when the environment sets the
	// value. The admin switches then show the value but cannot change it.
	EnabledLocked bool
	KevLocked     bool
}

// DefaultConfig returns the documented defaults with no routes.
func DefaultConfig() Config {
	return Config{
		Enabled:      true,
		Routes:       map[string]Route{},
		Threshold:    defaultThreshold,
		SessionTTL:   30 * time.Minute,
		KevModel:     DefaultKevModel,
		KevTimeout:   2 * time.Second,
		KevThreshold: 0.5,
		KevEnabled:   true,
	}
}

// ConfigFromEnv reads the configuration from environment variables.
func ConfigFromEnv(lookup envconf.Lookup) (Config, error) {
	r := envconf.New(lookup)
	def := DefaultConfig()
	cfg := Config{
		Enabled:      r.Bool(EnvEnabled, def.Enabled),
		Routes:       map[string]Route{},
		Threshold:    r.Int(EnvThreshold, def.Threshold),
		SessionTTL:   r.Duration(EnvSessionTTL, def.SessionTTL),
		KevModel:     r.String(EnvKevModel, def.KevModel),
		KevTimeout:   r.Duration(EnvKevTimeout, def.KevTimeout),
		KevThreshold: r.Float(EnvKevThreshold, def.KevThreshold, 0, 1),
		KevEnabled:   r.Bool(EnvKevEnabled, def.KevEnabled),

		EnabledLocked: r.Raw(EnvEnabled) != "",
		KevLocked:     r.Raw(EnvKevEnabled) != "",
	}
	if strings.EqualFold(cfg.KevModel, "off") {
		// No Kev model: nothing for the switch to turn on.
		cfg.KevModel = ""
		cfg.KevEnabled = false
		cfg.KevLocked = true
	}
	if cfg.Threshold < 1 {
		r.Fail(EnvThreshold, "%d must be at least 1", cfg.Threshold)
		cfg.Threshold = def.Threshold
	}
	if raw := r.Raw(EnvRoutes); raw != "" {
		var routes map[string]Route
		if err := json.Unmarshal([]byte(raw), &routes); err != nil {
			r.Fail(EnvRoutes, "not a JSON object of {\"alias\":{\"easy\":...,\"hard\":...}}: %v", err)
		}
		for alias, route := range routes {
			alias = strings.TrimSpace(alias)
			route.Easy = strings.TrimSpace(route.Easy)
			route.Hard = strings.TrimSpace(route.Hard)
			if alias == "" || route.Easy == "" || route.Hard == "" {
				r.Fail(EnvRoutes, "route %q needs a non-empty alias, easy model, and hard model", alias)
				continue
			}
			cfg.Routes[alias] = route
		}
	}
	return cfg, r.Err()
}

// Aliases returns the routed aliases, sorted.
func (c Config) Aliases() []string {
	out := make([]string, 0, len(c.Routes))
	for alias := range c.Routes {
		out = append(out, alias)
	}
	sort.Strings(out)
	return out
}
