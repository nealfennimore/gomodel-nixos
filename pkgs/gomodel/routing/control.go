package main

import (
	"net/http"
	"sort"
	"sync"

	"github.com/labstack/echo/v5"

	"github.com/enterpilot/gomodel/cmd/gomodel-routing/adaptive"
	"github.com/enterpilot/gomodel/cmd/gomodel-routing/smartroute"
	"github.com/enterpilot/gomodel/ext"
	"github.com/enterpilot/gomodel/internal/admin"
)

// Keys of the run-time settings. The Settings page of the admin dashboard
// shows them; the Routing page links there.
const (
	SettingSmartEnabled = "routing.smart.enabled"
	SettingSmartKev     = "routing.smart.kev"
	SettingObjective    = "routing.adaptive.objective"
)

var onOff = []ext.SettingOption{
	{Value: "on", Label: "On"},
	{Value: "off", Label: "Off"},
}

func onOffValue(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// setting is one run-time setting. apply changes the live state; it is nil
// when the component is not registered, so the value is only shown.
type setting struct {
	mu    sync.Mutex
	desc  ext.SettingDescriptor
	apply func(value string) error
}

var _ ext.RuntimeSetting = (*setting)(nil)

func (s *setting) Descriptor() ext.SettingDescriptor {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.desc
	d.Options = append([]ext.SettingOption(nil), s.desc.Options...)
	return d
}

func (s *setting) Apply(value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.apply != nil {
		if err := s.apply(value); err != nil {
			return err
		}
	}
	s.desc.Value = value
	return nil
}

// control holds the live components and their settings, for the admin API.
type control struct {
	smartCfg    smartroute.Config
	router      *smartroute.Router // nil when smart routing is not registered
	adaptiveCfg adaptive.Config
	selector    *adaptive.Selector // nil when adaptive routing is not registered
	settings    []*setting
}

func newControl(smartCfg smartroute.Config, router *smartroute.Router, adaptiveCfg adaptive.Config, selector *adaptive.Selector) *control {
	c := &control{smartCfg: smartCfg, router: router, adaptiveCfg: adaptiveCfg, selector: selector}

	smartOn := smartCfg.Enabled
	var applySmart func(string) error
	if router != nil {
		applySmart = func(v string) error { router.SetEnabled(v == "on"); return nil }
	}
	c.settings = append(c.settings, &setting{
		desc: ext.SettingDescriptor{
			Key:         SettingSmartEnabled,
			Label:       "Smart tier routing",
			Description: "Send each request for a routed alias to its easy or hard model.",
			Value:       onOffValue(smartOn),
			Locked:      smartCfg.EnabledLocked,
			ManagedBy:   managedBy(smartCfg.EnabledLocked, smartroute.EnvEnabled),
			Options:     onOff,
		},
		apply: applySmart,
	})

	kevOn := smartCfg.KevEnabled && smartCfg.KevModel != ""
	var applyKev func(string) error
	if router != nil {
		applyKev = func(v string) error { router.SetKevEnabled(v == "on"); return nil }
	}
	c.settings = append(c.settings, &setting{
		desc: ext.SettingDescriptor{
			Key:         SettingSmartKev,
			Label:       "Kev tier decisions",
			Description: "Ask the Kev decision model for the tier. Off: the deterministic score decides alone.",
			Value:       onOffValue(kevOn),
			Locked:      smartCfg.KevLocked,
			ManagedBy:   managedBy(smartCfg.KevLocked, smartroute.EnvKevEnabled),
			Options:     onOff,
		},
		apply: applyKev,
	})

	var applyObjective func(string) error
	if selector != nil {
		applyObjective = func(v string) error { return selector.SetObjective(adaptive.Objective(v)) }
	}
	c.settings = append(c.settings, &setting{
		desc: ext.SettingDescriptor{
			Key:         SettingObjective,
			Label:       "Adaptive routing objective",
			Description: "How price enters the weight of a target of an adaptive virtual model.",
			Value:       string(adaptiveCfg.Objective),
			Locked:      adaptiveCfg.ObjectiveLocked,
			ManagedBy:   managedBy(adaptiveCfg.ObjectiveLocked, adaptive.EnvObjective),
			Options: []ext.SettingOption{
				{Value: string(adaptive.ObjectiveBalanced), Label: "Balanced", Description: "Latency and price count the same."},
				{Value: string(adaptive.ObjectiveLatency), Label: "Latency", Description: "Price does not count."},
				{Value: string(adaptive.ObjectiveCost), Label: "Cost", Description: "Price counts twice."},
			},
		},
		apply: applyObjective,
	})
	return c
}

func managedBy(locked bool, env string) string {
	if !locked {
		return ""
	}
	return env
}

// register adds the settings and the admin route to registry.
func (c *control) register(registry *ext.Registry) {
	for _, s := range c.settings {
		registry.RegisterSetting(s)
	}
	registry.RegisterAdminRoutes(func(g *echo.Group) {
		g.GET("/routing", c.handleRouting, admin.RequireGlobalScope())
	})
}

type routeView struct {
	Alias  string `json:"alias"`
	Easy   string `json:"easy"`
	Hard   string `json:"hard"`
	Source string `json:"source"`
}

type smartView struct {
	Enabled           bool        `json:"enabled"`
	Registered        bool        `json:"registered"`
	KevEnabled        bool        `json:"kev_enabled"`
	Routes            []routeView `json:"routes"`
	Threshold         int         `json:"threshold"`
	KevModel          string      `json:"kev_model"`
	KevThreshold      float64     `json:"kev_threshold"`
	KevTimeoutMS      int64       `json:"kev_timeout_ms"`
	SessionTTLSeconds float64     `json:"session_ttl_seconds"`
	Pins              int         `json:"pins"`
}

type adaptiveView struct {
	Enabled             bool                      `json:"enabled"`
	Registered          bool                      `json:"registered"`
	Objective           string                    `json:"objective"`
	MinWeightFraction   float64                   `json:"min_weight_fraction"`
	CooldownBaseSeconds float64                   `json:"cooldown_base_seconds"`
	CooldownMaxSeconds  float64                   `json:"cooldown_max_seconds"`
	WarmCacheWeight     float64                   `json:"warm_cache_weight"`
	WarmCacheTTLSeconds float64                   `json:"warm_cache_ttl_seconds"`
	VirtualModels       []adaptive.SourceSnapshot `json:"virtual_models"`
}

type routingView struct {
	Smart    smartView               `json:"smart"`
	Adaptive adaptiveView            `json:"adaptive"`
	Settings []ext.SettingDescriptor `json:"settings"`
}

// view builds the admin view. It holds model names and numbers only: the
// configuration has no credentials.
func (c *control) view() routingView {
	sc := c.smartCfg
	smart := smartView{
		Enabled:           sc.Enabled,
		KevEnabled:        sc.KevEnabled && sc.KevModel != "",
		Routes:            []routeView{},
		Threshold:         sc.Threshold,
		KevModel:          sc.KevModel,
		KevThreshold:      sc.KevThreshold,
		KevTimeoutMS:      sc.KevTimeout.Milliseconds(),
		SessionTTLSeconds: sc.SessionTTL.Seconds(),
	}
	if c.router != nil {
		smart.Registered = true
		smart.Enabled = c.router.Enabled()
		smart.KevEnabled = c.router.KevEnabled()
		smart.Pins = int(c.router.PinCount())
	}
	for _, alias := range sc.Aliases() {
		r := sc.Routes[alias]
		smart.Routes = append(smart.Routes, routeView{Alias: alias, Easy: r.Easy, Hard: r.Hard, Source: "nixos"})
	}

	ac := c.adaptiveCfg
	if c.selector != nil {
		ac = c.selector.Config()
	}
	adapt := adaptiveView{
		Enabled:             ac.Enabled,
		Objective:           string(ac.Objective),
		MinWeightFraction:   ac.MinWeightFraction,
		CooldownBaseSeconds: ac.CooldownBase.Seconds(),
		CooldownMaxSeconds:  ac.CooldownMax.Seconds(),
		WarmCacheWeight:     ac.WarmCacheWeight,
		WarmCacheTTLSeconds: ac.WarmCacheTTL.Seconds(),
		VirtualModels:       []adaptive.SourceSnapshot{},
	}
	if c.selector != nil {
		adapt.Registered = true
		adapt.VirtualModels = c.selector.Snapshot()
	}

	settings := make([]ext.SettingDescriptor, 0, len(c.settings))
	for _, s := range c.settings {
		settings = append(settings, s.Descriptor())
	}
	sort.Slice(settings, func(i, j int) bool { return settings[i].Key < settings[j].Key })
	return routingView{Smart: smart, Adaptive: adapt, Settings: settings}
}

func (c *control) handleRouting(ctx *echo.Context) error {
	return ctx.JSON(http.StatusOK, c.view())
}
