package main

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/enterpilot/gomodel/ext"
)

func lookupFrom(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	}
}

func TestRegisterDefaults(t *testing.T) {
	registry := &ext.Registry{}
	reg := prometheus.NewRegistry()
	require.NoError(t, register(registry, reg, lookupFrom(nil)))
	assert.Empty(t, registry.Rewriters(), "no routes leaves smart routing idle")
	require.NotNil(t, registry.RouteSelector())
	assert.Equal(t, "adaptive-routing", registry.RouteSelector().Name())
}

func TestRegisterBoth(t *testing.T) {
	registry := &ext.Registry{}
	reg := prometheus.NewRegistry()
	env := map[string]string{
		"PRO_SMART_ROUTING_ROUTES": `{"normal":{"easy":"normal-easy","hard":"normal-hard"}}`,
	}
	require.NoError(t, register(registry, reg, lookupFrom(env)))
	require.Len(t, registry.Rewriters(), 1)
	assert.Equal(t, "smart-routing", registry.Rewriters()[0].Name())
	_, isInferenceAware := registry.Rewriters()[0].(ext.InferenceAware)
	assert.True(t, isInferenceAware)

	families, err := reg.Gather()
	require.NoError(t, err)
	names := map[string]bool{}
	for _, family := range families {
		names[family.GetName()] = true
	}
	assert.True(t, names["gomodel_pro_smartroute_session_pins"], names)
}

func TestRegisterDisabled(t *testing.T) {
	registry := &ext.Registry{}
	env := map[string]string{
		"PRO_SMART_ROUTING_ENABLED": "false",
		"PRO_SMART_ROUTING_ROUTES":  `{"normal":{"easy":"a","hard":"b"}}`,
		"PRO_ROUTING_ENABLED":       "false",
	}
	require.NoError(t, register(registry, prometheus.NewRegistry(), lookupFrom(env)))
	assert.Empty(t, registry.Rewriters())
	assert.Nil(t, registry.RouteSelector())
}

func TestRegisterRejectsBadSettings(t *testing.T) {
	err := register(&ext.Registry{}, prometheus.NewRegistry(), lookupFrom(map[string]string{
		"PRO_ROUTING_OBJECTIVE": "fastest",
	}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "PRO_ROUTING_OBJECTIVE")
}
