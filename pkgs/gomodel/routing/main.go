// Command gomodel-routing is the GoModel gateway with intelligent routing:
// smart tier routing decided by a Kev decision model, and the adaptive
// route selector. It registers both on the public ext API, then runs the
// stock gateway.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/enterpilot/gomodel/cmd/gomodel-routing/adaptive"
	"github.com/enterpilot/gomodel/cmd/gomodel-routing/smartroute"
	"github.com/enterpilot/gomodel/ext"
	"github.com/enterpilot/gomodel/run"
)

func main() {
	if err := register(ext.Default, prometheus.DefaultRegisterer, os.LookupEnv); err != nil {
		fmt.Fprintf(os.Stderr, "gomodel: intelligent routing configuration: %v\n", err)
		os.Exit(2)
	}
	err := run.Run(context.Background(), run.Options{ProductName: "gomodel"})
	if code := run.ExitCode(err); code != 0 {
		os.Exit(code)
	}
}

// register reads both configurations and registers the enabled extensions.
func register(registry *ext.Registry, reg prometheus.Registerer, lookup func(string) (string, bool)) error {
	smartCfg, err := smartroute.ConfigFromEnv(lookup)
	if err != nil {
		return err
	}
	adaptiveCfg, err := adaptive.ConfigFromEnv(lookup)
	if err != nil {
		return err
	}

	switch {
	case !smartCfg.Enabled:
		slog.Info("smart tier routing is disabled", "env", smartroute.EnvEnabled)
	case len(smartCfg.Routes) == 0:
		slog.Info("smart tier routing is idle: set routes to use it", "env", smartroute.EnvRoutes)
	default:
		var router *smartroute.Router
		metrics := smartroute.NewMetrics(reg, func() float64 { return router.PinCount() })
		router = smartroute.New(smartCfg, metrics, slog.Default())
		registry.RegisterRewriter(router)
		slog.Info("smart tier routing enabled",
			"routes", smartCfg.Aliases(),
			"threshold", smartCfg.Threshold,
			"kev_model", smartCfg.KevModel,
			"session_ttl", smartCfg.SessionTTL.String())
	}

	if adaptiveCfg.Enabled {
		registry.RegisterRouteSelector(adaptive.New(adaptiveCfg, adaptive.NewMetrics(reg)))
		slog.Info("adaptive routing enabled", "objective", adaptiveCfg.Objective)
	} else {
		slog.Info("adaptive routing is disabled", "env", adaptive.EnvEnabled)
	}
	return nil
}
