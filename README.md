# GoModel for Nix and NixOS

This flake packages [GoModel](https://github.com/ENTERPILOT/GoModel), an OpenAI-compatible AI gateway, for Nix. It also gives a NixOS module, `services.gomodel`, and a NixOS VM test.

The packaged version is 0.2.10. The pins are in `pkgs/gomodel/sources.json`.

## Contents

| Path | Purpose |
| --- | --- |
| `pkgs/gomodel/package.nix` | The `gomodel` binary, built with Go 1.27, with the dashboard embedded. |
| `pkgs/gomodel/dashboard.nix` | The Svelte admin dashboard, built with `buildNpmPackage`. |
| `pkgs/gomodel/routing/` | The Go source of the intelligent routing build: `smartroute`, `adaptive`, and the `main` package. |
| `pkgs/gomodel/sources.json` | The version, commit, and hashes. |
| `pkgs/gomodel/update.sh` | The script that bumps `sources.json` to a new release. |
| `overlays/go/overlay.nix` | Pins a newer Go 1.27 patch release than nixpkgs has. The flake applies it to `gomodel` only. |
| `overlays/go/sources.json` | The Go version and hash. If the file is `{}`, nixpkgs Go is used. |
| `overlays/go/update.sh` | The script that sets or clears the Go pin. `pkgs/gomodel/update.sh` runs it. |
| `nixos/module.nix` | The `services.gomodel` NixOS module. |
| `nixos/tests/gomodel.nix` | The NixOS VM test. |

## Flake outputs

| Output | Description |
| --- | --- |
| `packages.<system>.gomodel` | The static binary, the same as the upstream release build. This is also `default`. |
| `packages.<system>.gomodel-swagger` | The binary with `-tags swagger`. Set `SWAGGER_ENABLED=true` to serve `/swagger/index.html`. |
| `packages.<system>.gomodel-plugins` | The cgo binary for Go shared-object plugins. |
| `packages.<system>.gomodel-routing` | The gateway with intelligent routing: smart tiers decided by Kev, and adaptive target selection. The binary is also named `gomodel`. |
| `packages.<system>.gomodel-dashboard` | The built dashboard bundle alone. |
| `overlays.default` | Adds `gomodel` and `gomodel-plugins` to `pkgs`. The Go pin applies to these two packages only. |
| `nixosModules.default` | The `services.gomodel` module. |
| `checks.<system>.gomodel` | The package build. The build runs the upstream unit tests. |
| `checks.x86_64-linux.nixos-test` | The VM test. |

## Build and run the package

```sh
nix build .#gomodel
./result/bin/gomodel --version
OPENAI_API_KEY=sk-... nix run .#gomodel
```

The gateway listens on port 8080. Open `http://localhost:8080/admin/dashboard` for the dashboard.

## Use the NixOS module

Add this flake as an input, and import the module:

```nix
{
  inputs.gomodel.url = "path:/home/neal/Documents/gomodel";

  outputs = { nixpkgs, gomodel, ... }: {
    nixosConfigurations.myhost = nixpkgs.lib.nixosSystem {
      system = "x86_64-linux";
      modules = [
        gomodel.nixosModules.default
        ./configuration.nix
      ];
    };
  };
}
```

Then configure the service:

```nix
{
  services.gomodel = {
    enable = true;
    port = 8080;
    openFirewall = true;

    # Secrets: GOMODEL_MASTER_KEY=..., ANTHROPIC_API_KEY=...
    environmentFiles = [ "/run/secrets/gomodel.env" ];

    # Secret files. The service reads them from /run/credentials/gomodel.service/.
    credentials.openai = "/run/secrets/openai-api-key";

    settings = {
      providers.openai = {
        type = "openai";
        api_key = "\${file:/run/credentials/gomodel.service/openai}";
      };
      providers.anthropic = {
        type = "anthropic";
        api_key = "\${ANTHROPIC_API_KEY}";
      };
    };

    metrics.enable = true;

    environment.LOG_LEVEL = "info";
  };
}
```

### Module options

| Option | Default | Description |
| --- | --- | --- |
| `enable` | `false` | Enables the service. |
| `package` | this flake's `gomodel` | The package to run. Set it to `gomodel-plugins` for plugin support. |
| `port` | `8080` | The TCP port. It sets `PORT`. |
| `openFirewall` | `false` | Opens the port in the firewall. |
| `settings` | `{ }` | The content of `config.yaml`, as Nix attributes. |
| `configFile` | `null` | A `config.yaml` file. If you set it, the module ignores `settings`. |
| `environment` | `{ }` | Environment variables. See the upstream `.env.template` for the names. |
| `environmentFiles` | `[ ]` | systemd environment files, for secrets. |
| `credentials` | `{ }` | Secret files for systemd `LoadCredential`. |
| `encryption.keyFile` | `null` | A key file that encrypts dashboard-managed secrets in the database. |
| `encryption.previousKeyFile` | `null` | The old key file during a key rotation. |
| `metrics.enable` | `false` | Enables the Prometheus endpoint. |
| `metrics.path` | `/metrics` | The HTTP path of the Prometheus endpoint. |
| `database.createLocally` | `false` | Creates a local PostgreSQL database and sets `STORAGE_TYPE=postgresql`. |
| `redis.createLocally` | `false` | Starts a local Redis on a Unix socket and sets `REDIS_URL`. |
| `disableVersionCheck` | `true` | Sets `GOMODEL_VERSION_CHECK_ENABLED=false`. Nix controls the updates. |

### Intelligent routing

The routing options require the `gomodel-routing` package. This example uses the flake's overlay to get that package from `pkgs`.

```nix
{
  services.gomodel = {
    package = pkgs.gomodel-routing;
    routing.smart.routes.chat = {
      easy = "openai/gpt-5.4-mini";
      hard = "hard-chat";
    };
    settings.virtual_models = [
      {
        source = "decision_virtual_model";
        target = "kev/kev-9b";
      }
      {
        source = "hard-chat";
        strategy = "adaptive";
        targets = [
          { model = "openai/gpt-5.4"; }
          { model = "anthropic/claude-sonnet-4-6"; }
        ];
      }
    ];
  };
}
```

The example assumes that the service configuration defines the `openai`, `anthropic`, and `kev` providers. The classifier calls the `decision_virtual_model` alias.

| Option under `services.gomodel.routing` | Default | Environment variable |
| --- | --- | --- |
| `smart.enable` | `null` (dashboard switch, starts on) | `PRO_SMART_ROUTING_ENABLED` |
| `smart.routes` | `{}` | `PRO_SMART_ROUTING_ROUTES` |
| `smart.threshold` | `4` | `PRO_SMART_ROUTING_THRESHOLD` |
| `smart.sessionTTL` | `"30m"` | `PRO_SMART_ROUTING_SESSION_TTL` |
| `smart.kevModel` | `"decision_virtual_model"` | `PRO_SMART_ROUTING_KEV_MODEL` |
| `smart.kevThreshold` | `0.5` | `PRO_SMART_ROUTING_KEV_THRESHOLD` |
| `smart.kevEnable` | `null` (dashboard switch, starts on) | `PRO_SMART_ROUTING_KEV_ENABLED` |
| `smart.kevTimeout` | `"2s"` in the gateway | `PRO_SMART_ROUTING_KEV_TIMEOUT` |
| `adaptive.enable` | `true` | `PRO_ROUTING_ENABLED` |
| `adaptive.objective` | `null` (dashboard setting, starts at `"balanced"`) | `PRO_ROUTING_OBJECTIVE` |
| `adaptive.minWeightFraction` | `0.05` | `PRO_ROUTING_MIN_WEIGHT_FRACTION` |
| `adaptive.cooldownBase` | `"30s"` | `PRO_ROUTING_COOLDOWN_BASE` |
| `adaptive.cooldownMax` | `"5m"` | `PRO_ROUTING_COOLDOWN_MAX` |
| `adaptive.warmCacheWeight` | `8` | `PRO_ROUTING_WARM_CACHE_WEIGHT` |
| `adaptive.warmCacheTTL` | `"10m"` | `PRO_ROUTING_WARM_CACHE_TTL` |

#### Routing in the dashboard

The admin dashboard shows the routing state and the routing decisions:

- The Settings page has three switches: smart tier routing, Kev tier decisions, and the adaptive objective. GoModel keeps a changed value in its database. If a NixOS option sets the value, the switch is locked and shows "managed by" the environment variable.
- The `GET /admin/routing` endpoint returns the routes, the thresholds, the Kev model, the session pin count, and the state of each adaptive target: weight, latency, in-flight count, and cooldown.
- In the request log, a routed request has a "routed" mark with its tier. The mark tooltip gives the alias, the target, and the decision source. The "Rewritten" tab of the request shows the decision: the source, the Kev probability, the score and its signals, the fallback reason, and the session pin.

GoModel 0.2.10 does not record the reason of an adaptive selection in the request log. The request log shows the selected target as the resolved model. The `GET /admin/routing` endpoint shows the last selection and its reason for each adaptive virtual model.

### Secrets

Do not put secrets in `settings` or `environment`. Nix writes these values to the Nix store, and all users can read the store.

Use one of these two methods:

1. Put `NAME=value` lines in a file, and add the file to `environmentFiles`. Write `${NAME}` in `settings`, or use a variable that GoModel reads directly, for example `GOMODEL_MASTER_KEY`.
2. Add a secret file to `credentials`. Write `${file:/run/credentials/gomodel.service/<name>}` in `settings`.

In a Nix string, write `\${` to get a literal `${`.

### Encryption at rest

GoModel keeps the secrets that you add in the dashboard in its database. Examples are provider keys and MCP server headers. If no encryption key is set, these secrets are in plaintext.

To encrypt them, do these steps:

1. Make a key file. Use your secret manager, for example sops-nix or agenix.

   ```sh
   openssl rand -base64 32 > /run/secrets/gomodel-encryption-key
   ```

2. Set the option:

   ```nix
   services.gomodel.encryption.keyFile = "/run/secrets/gomodel-encryption-key";
   ```

systemd loads the file as a credential. The key does not go into the Nix store or the unit file. Use a string path, not a Nix path literal.

Do not lose the key. Without it, the encrypted secrets are lost, and GoModel does not start against the database. Keep the key separate from the database backups.

The key does not encrypt secrets that are already in the database. GoModel encrypts each one when you save it again. To change the key, set `encryption.previousKeyFile` to the old key and `encryption.keyFile` to the new key. Remove `previousKeyFile` after the rotation.

### Files and directories

| Path | Content |
| --- | --- |
| `/var/lib/gomodel/data/` | The SQLite database, media files, and the install identity. |
| `/var/lib/gomodel/config/config.yaml` | A link to `/etc/gomodel/config.yaml`, or to `configFile`. |
| `/var/cache/gomodel/` | The model catalog cache. |
| `/run/gomodel/gomodel.pid` | The PID file. |

The service runs as a dynamic user with the name `gomodel`.

### Reload

GoModel reads its configuration again when it gets `SIGHUP`. If only `settings` changes, `nixos-rebuild switch` reloads the service and does not restart it. A change to `environment`, `port`, or the package restarts the service.

To reload manually, run this command:

```sh
systemctl reload gomodel
```

### Local PostgreSQL and Redis

```nix
{
  services.gomodel = {
    enable = true;
    database.createLocally = true;
    redis.createLocally = true;
  };
}
```

GoModel connects to PostgreSQL through `/run/postgresql` with peer authentication. Redis listens on `/run/redis-gomodel/redis.sock`. The local Redis instance holds the model registry cache. To use it for the response cache too, set `cache.response.simple.redis.url = "\${REDIS_URL}"` in `settings`.

### Prometheus metrics

Set `metrics.enable = true` to serve metrics at `/metrics`. The endpoint does not need authentication, even if you set a master key.

Do not set `openFirewall = true` if the metrics must stay private. All clients that can reach the port can read the endpoint. Let Prometheus scrape on the local host, or use a reverse proxy that limits access to the path.

```nix
{
  services.prometheus.scrapeConfigs = [
    {
      job_name = "gomodel";
      static_configs = [ { targets = [ "127.0.0.1:8080" ]; } ];
    }
  ];
}
```

### Network exposure

GoModel listens on all network interfaces. It has no option for a bind address. Keep `openFirewall = false` if a reverse proxy on the same host is the only client. If the proxy sends `X-Forwarded-For`, set `SERVER_TRUSTED_PROXIES` in `environment`.

## Plugins

The `gomodel-plugins` package builds with cgo. Its wrapper adds Go 1.27 and a C compiler to `PATH`, so `gomodel plugin build` uses the same toolchain as the gateway. A plugin must use the same toolchain and build flags as the gateway that loads it.

```sh
nix shell .#gomodel-plugins -c gomodel plugin build -o myplugin.so ./myplugin
```

Then set `PLUGINS_ENABLED = "true"` and the plugin settings in the module.

## Intelligent routing build

The `gomodel-routing` package implements the [intelligent routing](https://gomodel.enterpilot.io/docs/pro/intelligent-routing) features of GoModel Pro from the public documentation. It does not use GoModel Pro code.

### How it works

The source in `pkgs/gomodel/routing/` is a `main` package that registers two extensions on the public `ext` API of GoModel. Then it starts the unchanged gateway with `run.Run`.

- `smartroute` is an `ext.RequestRewriter`. It runs before model resolution and changes the `model` field of a routed alias to the easy or the hard model.
- `adaptive` is an `ext.RouteSelector`. The gateway calls it for each virtual model with `strategy: adaptive`.

A `.so` plugin cannot do this work. GoModel 0.2.10 runs plugin hooks only after routing, and it refuses a change to `model` after routing.

The build copies `pkgs/gomodel/routing/` into the upstream tree as `cmd/gomodel-routing`. The code imports only modules that upstream already vendors. Thus `vendorHash` is the same for `gomodel` and `gomodel-routing`, and `update.sh` needs no change. If a GoModel release changes the `ext` API, the `gomodel-routing` build fails, and the update workflow shows the failure.

### Smart tiers

For each request to an alias in `smart.routes`, the gateway selects the tier in this order:

1. `X-GoModel-Smart-Routing: off` skips classification. The request keeps the alias.
2. `X-GoModel-Tier: easy` or `hard` forces the tier. The session pin does not change.
3. An explicit reasoning request selects `hard`: `reasoning_effort` (or `reasoning.effort`) of `medium` or higher, or an Anthropic `thinking` block that is not `disabled`.
4. A live `hard` pin for the session selects `hard`.
5. Kev decides. The gateway sends the deterministic score, its signals, and the latest user message to the `smart.kevModel` model. A probability at or above `PRO_SMART_ROUTING_KEV_THRESHOLD` (default `0.5`) selects `hard`.
6. If Kev fails, times out, or gives no answer, the deterministic score decides. A score at or above `smart.threshold` selects `hard`.

Kev calls go through the gateway, the same as `POST /v1/decisions`. They use the user path `<request path>/extensions/smart-routing`. Set `smart.kevModel` to `"off"` to use the score only.

The pin is per alias and session, escalation-only, with a sliding lifetime of `smart.sessionTTL`. The session is the one that GoModel detects. Without a session header, GoModel groups requests by their opening turn.

Each routed response has the headers `X-GoModel-Pro-Tier`, `X-GoModel-Pro-Tier-Target`, and `X-GoModel-Pro-Tier-Score`. The request log records the verdict, the score signals, the Kev probability, and the fallback reason in the `smart-routing` revision detail.

### Adaptive selection

The selector uses power-of-two choices. It draws two targets in proportion to their weights, then it selects the target with the lower load: the latency estimate times the in-flight requests plus one.

- The latency estimate is a peak-EWMA of each upstream attempt. For a stream, it is the time to stream start.
- A `429` starts a cooldown of `adaptive.cooldownBase`. Each further trigger doubles it, up to `adaptive.cooldownMax`. A success resets the doubling.
- A `401`, `403`, or `404` starts a cooldown of `adaptive.cooldownMax`.
- Three `5xx` or network failures in a row start a cooldown. A client cancel does not count.
- The `latency` objective uses latency and health. `balanced` also divides the weight by the relative price. `cost` divides it by the square of the relative price.
- Each available target keeps at least `adaptive.minWeightFraction` of the largest weight.
- The target that last served a session gets the `adaptive.warmCacheWeight` multiplier for `adaptive.warmCacheTTL`.
- The gateway session pin holds while its target is healthy. A cooldown releases it.

### Metrics

| Metric | Labels |
| --- | --- |
| `gomodel_pro_smartroute_requests_total` | `route`, `tier`, `source` |
| `gomodel_pro_smartroute_escalations_total` | `route` |
| `gomodel_pro_smartroute_bypass_total` | `route` |
| `gomodel_pro_smartroute_score` (histogram) | `route` |
| `gomodel_pro_smartroute_kev_duration_seconds` (histogram) | none |
| `gomodel_pro_smartroute_kev_probability` (histogram) | none |
| `gomodel_pro_smartroute_kev_errors_total` | `reason` |
| `gomodel_pro_smartroute_session_pins` | none |
| `gomodel_pro_routing_selections_total` | `source`, `target`, `reason` |
| `gomodel_pro_routing_declines_total` | `reason` |
| `gomodel_pro_routing_outcomes_total` | `target`, `result` |
| `gomodel_pro_routing_cooldowns_total` | `target`, `reason` |
| `gomodel_pro_routing_session_affinity_total` | `outcome` (`honored`, `released`) |
| `gomodel_pro_routing_latency_estimate_seconds` | `target` |

Set `metrics.enable = true` to serve `/metrics`.

## Update to a new release

Run the update script on a machine with network access. The dev shell contains all the tools that the script uses.

```sh
nix develop
./pkgs/gomodel/update.sh            # latest release
./pkgs/gomodel/update.sh 0.1.104    # a specific release
nix build .#gomodel -L
nix build .#checks.x86_64-linux.nixos-test -L
```

If a new release needs a newer Go version, the script shows a warning. Then change `buildGo127Module` and `go_1_27` in `package.nix`.

The workflow `.github/workflows/update-gomodel.yml` does these steps every day at 06:17 UTC. If a new release exists, the workflow opens a pull request on the branch `update/gomodel`. If the build or the VM test fails, the pull request is a draft. To start the workflow manually, run `gh workflow run update-gomodel.yml -f version=0.1.104`.

## Run the tests

```sh
nix flake check -L
```

The VM test starts two machines and a client:

- `sqlite` uses the default SQLite storage.
- `postgres` uses `database.createLocally` and `redis.createLocally`.

On each machine, the test makes sure that:

- The health endpoints return success.
- A request without the master key gets HTTP 401.
- A chat completion goes through to a mock provider, with the API key from `credentials`.
- The dashboard loads.
- The metrics endpoint answers only on the machine that enables it.
- The encryption key loads from a credential, and it is not in the unit file.
- `systemctl reload` keeps the same process.

The client connects through the firewall.
