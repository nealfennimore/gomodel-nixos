package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/enterpilot/gomodel/ext"
)

func settingByKey(t *testing.T, registry *ext.Registry, key string) ext.RuntimeSetting {
	t.Helper()
	for _, s := range registry.Settings() {
		if s.Descriptor().Key == key {
			return s
		}
	}
	t.Fatalf("setting %q is not registered", key)
	return nil
}

func fetchRoutingView(t *testing.T, registry *ext.Registry) routingView {
	t.Helper()
	e := echo.New()
	g := e.Group("/admin")
	require.Len(t, registry.AdminRoutes(), 1)
	registry.AdminRoutes()[0](g)

	// The global-scope middleware lets a request without a scoped key pass.
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/routing", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var view routingView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	return view
}

func TestControlSwitchesChangeTheLiveRouter(t *testing.T) {
	registry := &ext.Registry{}
	env := map[string]string{
		"PRO_SMART_ROUTING_ROUTES":    `{"smart":{"easy":"small","hard":"big"}}`,
		"PRO_SMART_ROUTING_KEV_MODEL": "off",
	}
	require.NoError(t, register(registry, prometheus.NewRegistry(), lookupFrom(env)))
	require.Len(t, registry.Rewriters(), 1)
	rw := registry.Rewriters()[0]
	body := []byte(`{"model":"smart","messages":[{"role":"user","content":"hi"}]}`)

	res, err := rw.Rewrite(context.Background(), ext.Input{Body: body})
	require.NoError(t, err)
	require.NotNil(t, res, "smart routing starts on when the environment does not set it")

	enabled := settingByKey(t, registry, SettingSmartEnabled)
	assert.False(t, enabled.Descriptor().Locked)
	require.NoError(t, enabled.Apply("off"))
	assert.Equal(t, "off", enabled.Descriptor().Value)
	res, err = rw.Rewrite(context.Background(), ext.Input{Body: body})
	require.NoError(t, err)
	assert.Nil(t, res, "the off switch stops routing")

	view := fetchRoutingView(t, registry)
	assert.True(t, view.Smart.Registered)
	assert.False(t, view.Smart.Enabled)
	assert.False(t, view.Smart.KevEnabled)
	require.Len(t, view.Smart.Routes, 1)
	assert.Equal(t, routeView{Alias: "smart", Easy: "small", Hard: "big", Source: "nixos"}, view.Smart.Routes[0])
	assert.Len(t, view.Settings, 3)

	// Without a Kev model the Kev switch is locked off.
	kev := settingByKey(t, registry, SettingSmartKev)
	assert.True(t, kev.Descriptor().Locked)
	assert.Equal(t, "off", kev.Descriptor().Value)
}

func TestControlLockedByEnvironment(t *testing.T) {
	registry := &ext.Registry{}
	env := map[string]string{
		"PRO_SMART_ROUTING_ENABLED":     "true",
		"PRO_SMART_ROUTING_KEV_ENABLED": "false",
		"PRO_SMART_ROUTING_ROUTES":      `{"smart":{"easy":"small","hard":"big"}}`,
		"PRO_ROUTING_OBJECTIVE":         "cost",
	}
	require.NoError(t, register(registry, prometheus.NewRegistry(), lookupFrom(env)))

	enabled := settingByKey(t, registry, SettingSmartEnabled).Descriptor()
	assert.True(t, enabled.Locked)
	assert.Equal(t, "PRO_SMART_ROUTING_ENABLED", enabled.ManagedBy)
	assert.Equal(t, "on", enabled.Value)

	kev := settingByKey(t, registry, SettingSmartKev).Descriptor()
	assert.True(t, kev.Locked)
	assert.Equal(t, "off", kev.Value)

	objective := settingByKey(t, registry, SettingObjective).Descriptor()
	assert.True(t, objective.Locked)
	assert.Equal(t, "cost", objective.Value)

	view := fetchRoutingView(t, registry)
	assert.False(t, view.Smart.KevEnabled)
	assert.Equal(t, "cost", view.Adaptive.Objective)
}

func TestControlObjectiveAndAdaptiveSnapshot(t *testing.T) {
	registry := &ext.Registry{}
	require.NoError(t, register(registry, prometheus.NewRegistry(), lookupFrom(nil)))
	require.NotNil(t, registry.RouteSelector())

	objective := settingByKey(t, registry, SettingObjective)
	assert.False(t, objective.Descriptor().Locked)
	require.NoError(t, objective.Apply("latency"))

	choice, ok := registry.RouteSelector().Select(ext.RouteRequest{
		Source: "pool",
		Candidates: []ext.RouteCandidate{
			{Provider: "a", Model: "m", Qualified: "a/m"},
			{Provider: "b", Model: "m", Qualified: "b/m"},
		},
	})
	require.True(t, ok)

	view := fetchRoutingView(t, registry)
	assert.True(t, view.Adaptive.Registered)
	assert.Equal(t, "latency", view.Adaptive.Objective)
	require.Len(t, view.Adaptive.VirtualModels, 1)
	vm := view.Adaptive.VirtualModels[0]
	assert.Equal(t, "pool", vm.Name)
	assert.Equal(t, choice, vm.LastSelected)
	assert.NotEmpty(t, vm.LastReason)
	require.Len(t, vm.Targets, 2)
	total := 0.0
	for _, target := range vm.Targets {
		assert.False(t, target.Cooling)
		total += target.Weight
	}
	assert.InDelta(t, 1.0, total, 0.001)

	// No routes: smart routing is not registered, and the view says so.
	assert.False(t, view.Smart.Registered)
	assert.Empty(t, view.Smart.Routes)
}
