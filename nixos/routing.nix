{ config, lib, ... }:

let
  cfg = config.services.gomodel;
  inherit (cfg.routing) smart adaptive;
  inherit (lib.types) nonEmptyStr;

  setting =
    type: default: description:
    lib.mkOption { inherit type default description; };
in
{
  options.services.gomodel.routing = {
    smart = {
      enable =
        setting (lib.types.nullOr lib.types.bool) null
          "Enable smart tier selection for configured aliases. If null, the switch on the dashboard Settings page decides, and it starts on. A true or false value locks the switch.";
      routes = setting (lib.types.attrsOf (
        lib.types.submodule {
          options = {
            easy = lib.mkOption {
              type = nonEmptyStr;
              description = "Model for the easy tier.";
            };
            hard = lib.mkOption {
              type = nonEmptyStr;
              description = "Model for the hard tier.";
            };
          };
        }
      )) { } "Map requested aliases to easy and hard models.";
      threshold = setting lib.types.int 4 "Minimum deterministic score for the hard tier if Kev fails.";
      sessionTTL =
        setting nonEmptyStr "30m"
          "Time that a smart tier pin stays active after the last session request.";
      kevModel = setting nonEmptyStr "decision_virtual_model" "Virtual model for Kev decisions.";
      kevEnable =
        setting (lib.types.nullOr lib.types.bool) null
          "Ask Kev for the tier. If null, the switch on the dashboard Settings page decides, and it starts on. A true or false value locks the switch.";
      kevThreshold = setting (lib.types.addCheck lib.types.number (
        value: value >= 0 && value <= 1
      )) 0.5 "Minimum probability from Kev for the hard tier.";
      kevTimeout =
        setting (lib.types.nullOr nonEmptyStr) null
          "Time limit for a Kev decision. The gateway sets the default.";
    };

    adaptive = {
      enable =
        setting lib.types.bool true
          "Enable the selector for virtual models with `strategy: adaptive`.";
      objective = setting (lib.types.nullOr (
        lib.types.enum [
          "balanced"
          "cost"
          "latency"
        ]
      )) null "Objective for adaptive target selection. If null, the dashboard Settings page decides, and it starts at balanced. A value locks the setting.";
      minWeightFraction = setting (lib.types.addCheck lib.types.number (
        value: value >= 0 && value <= 0.5
      )) 0.05 "Minimum weight of an available target as a fraction of the largest weight.";
      cooldownBase =
        setting nonEmptyStr "30s"
          "Initial cooldown after a rate limit or repeated failures.";
      cooldownMax = setting nonEmptyStr "5m" "Maximum cooldown for a target.";
      warmCacheWeight =
        setting lib.types.number 8
          "Weight multiplier for the target with a warm session cache.";
      warmCacheTTL =
        setting nonEmptyStr "10m"
          "Time that a target keeps its session cache weight multiplier.";
    };
  };

  config.services.gomodel.environment = lib.mkIf cfg.enable (
    lib.mapAttrs (_: lib.mkDefault) (
      {
        PRO_SMART_ROUTING_ROUTES = builtins.toJSON smart.routes;
        PRO_SMART_ROUTING_THRESHOLD = toString smart.threshold;
        PRO_SMART_ROUTING_SESSION_TTL = smart.sessionTTL;
        PRO_SMART_ROUTING_KEV_MODEL = smart.kevModel;
        PRO_SMART_ROUTING_KEV_THRESHOLD = builtins.toJSON smart.kevThreshold;
        PRO_ROUTING_ENABLED = lib.boolToString adaptive.enable;
        PRO_ROUTING_MIN_WEIGHT_FRACTION = builtins.toJSON adaptive.minWeightFraction;
        PRO_ROUTING_COOLDOWN_BASE = adaptive.cooldownBase;
        PRO_ROUTING_COOLDOWN_MAX = adaptive.cooldownMax;
        PRO_ROUTING_WARM_CACHE_WEIGHT = builtins.toJSON adaptive.warmCacheWeight;
        PRO_ROUTING_WARM_CACHE_TTL = adaptive.warmCacheTTL;
      }
      // lib.optionalAttrs (smart.kevTimeout != null) {
        PRO_SMART_ROUTING_KEV_TIMEOUT = smart.kevTimeout;
      }
      // lib.optionalAttrs (smart.enable != null) {
        PRO_SMART_ROUTING_ENABLED = lib.boolToString smart.enable;
      }
      // lib.optionalAttrs (smart.kevEnable != null) {
        PRO_SMART_ROUTING_KEV_ENABLED = lib.boolToString smart.kevEnable;
      }
      // lib.optionalAttrs (adaptive.objective != null) {
        PRO_ROUTING_OBJECTIVE = adaptive.objective;
      }
    )
  );
}
