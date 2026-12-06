# NixOS VM test for services.gomodel.
#
#   nix build .#checks.x86_64-linux.nixos-test -L
#
# Node "sqlite" uses the defaults (SQLite in the state directory) and routes a
# chat completion to a mock OpenAI-compatible provider. It also tests smart
# tiers with a mock Kev endpoint and adaptive routing with two targets.
# Node "postgres" uses the local PostgreSQL database and Redis cache options.
{ pkgs, nixosModule }:

let
  mockPort = 9999;
  mockOpenAI = {
    type = "openai";
    base_url = "http://127.0.0.1:${toString mockPort}/v1";
    api_key = "\${file:/run/credentials/gomodel.service/openai}";
  };

  mockProvider = {
    systemd.services.mock-provider = {
      wantedBy = [ "multi-user.target" ];
      before = [ "gomodel.service" ];
      serviceConfig = {
        ExecStart = "${pkgs.python3}/bin/python3 -I ${./mock-provider.py} ${toString mockPort}";
        DynamicUser = true;
      };
    };
  };

  common = {
    imports = [
      nixosModule
      mockProvider
    ];
    services.gomodel = {
      enable = true;
      openFirewall = true;
      environment.GOMODEL_OFFLINE = "true";
      environmentFiles = [ "/etc/gomodel-test.env" ];
      credentials.openai = "/etc/gomodel-test-openai-key";
      settings.providers.openai = mockOpenAI;
    };
    # Test secrets only. Real deployments use sops-nix, agenix or similar.
    environment.etc."gomodel-test.env".text = "GOMODEL_MASTER_KEY=test-master-key\n";
    environment.etc."gomodel-test-openai-key".text = "sk-test";
  };
in
pkgs.testers.runNixOSTest {
  name = "gomodel";

  nodes = {
    sqlite = {
      imports = [ common ];
      services.gomodel = {
        package = pkgs.gomodel-routing;
        metrics.enable = true;
        encryption.keyFile = "/etc/gomodel-test-encryption-key";
        routing = {
          smart.routes.smart-chat = {
            easy = "openai/mock-model";
            hard = "adaptive-chat";
          };
          adaptive = {
            objective = "latency";
            cooldownBase = "1m";
          };
        };
        settings = {
          providers = {
            openai.models = [ "mock-model" ];
            secondary = mockOpenAI // {
              models = [ "mock-alt" ];
            };
            kev = {
              type = "jev";
              base_url = "http://127.0.0.1:${toString mockPort}";
              models = [ "mock-kev" ];
            };
          };
          virtual_models = [
            {
              source = "smart-chat";
              target = "openai/mock-model";
            }
            {
              source = "decision_virtual_model";
              target = "kev/mock-kev";
            }
            {
              source = "adaptive-chat";
              strategy = "adaptive";
              failover = false;
              targets = [
                { model = "openai/mock-model"; }
                { model = "secondary/mock-alt"; }
              ];
            }
          ];
        };
      };
      environment.etc."gomodel-test-encryption-key".text = "test-encryption-key-not-for-production";
    };

    postgres = {
      imports = [ common ];
      services.gomodel = {
        port = 8081;
        database.createLocally = true;
        redis.createLocally = true;
      };
    };

    client = { };
  };

  testScript = ''
    import json
    import time
    from shlex import quote

    AUTH = "-H 'Authorization: Bearer test-master-key'"
    CHAT = (
      "-H 'Content-Type: application/json' "
      "-d '{\"model\":\"mock-model\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}'"
    )
    MOCK_STATE = "http://127.0.0.1:${toString mockPort}/test/state"
    JSON_HEADER = "-H 'Content-Type: application/json'"

    def set_mock(**state):
        sqlite.succeed(f"curl -sf -X PUT {JSON_HEADER} -d {quote(json.dumps(state))} {MOCK_STATE}")

    def kev_calls():
        return json.loads(sqlite.succeed(f"curl -sf {MOCK_STATE}"))["kev_calls"]

    def chat(model, content, headers=None, **params):
        payload = {
            "model": model,
            "messages": [{"role": "user", "content": content}],
            **params,
        }
        options = " ".join(f"-H {quote(f'{name}: {value}')}" for name, value in (headers or {}).items())
        out = sqlite.succeed(
            f"curl -sS -D - {AUTH} {JSON_HEADER} {options} -d {quote(json.dumps(payload))} "
            "http://127.0.0.1:8080/v1/chat/completions"
        )
        head, body = out.replace("\r\n", "\n").split("\n\n", 1)
        status_line, *fields = head.splitlines()
        status = int(status_line.split()[1])
        headers = dict(field.split(":", 1) for field in fields)
        response_headers = {name.lower(): value.strip() for name, value in headers.items()}
        return status, response_headers, json.loads(body)

    def check_tier(content, tier, target, headers=None, min_score=0, **params):
        status, response, body = chat("smart-chat", content, headers, **params)
        assert status == 200, body
        assert response["x-gomodel-pro-tier"] == tier, response
        assert response["x-gomodel-pro-tier-target"] == target, response
        assert int(response["x-gomodel-pro-tier-score"]) >= min_score, response

    # Never pipe into `grep -q`: it exits at the first match, and the writer
    # then fails under pipefail (curl exits with code 23).
    def check_gateway(node, port):
        node.wait_for_unit("gomodel.service")
        node.wait_for_open_port(port)
        node.wait_until_succeeds(f"curl -sf http://127.0.0.1:{port}/health/ready")

        # Authentication is on: GOMODEL_MASTER_KEY comes from the environment file.
        node.succeed(f"test $(curl -s -o /dev/null -w '%{{http_code}}' http://127.0.0.1:{port}/v1/models) = 401")

        # The model list comes from the mock provider.
        node.wait_until_succeeds(f"curl -sf {AUTH} http://127.0.0.1:{port}/v1/models | grep mock-model > /dev/null")

        # A chat completion goes through to the provider, with the API key from LoadCredential.
        out = json.loads(node.succeed(f"curl -sf {AUTH} {CHAT} http://127.0.0.1:{port}/v1/chat/completions"))
        assert out["choices"][0]["message"]["content"] == "hello from mock", out
        node.succeed("journalctl -u mock-provider.service | grep 'auth=Bearer sk-test' > /dev/null")

        # The embedded dashboard is served.
        node.succeed(f"curl -sfL http://127.0.0.1:{port}/admin/dashboard | grep /admin/static/ > /dev/null")

        # SIGHUP reload keeps the same process.
        pid = node.succeed("systemctl show -P MainPID gomodel.service").strip()
        node.succeed("systemctl reload gomodel.service")
        node.wait_until_succeeds("journalctl -u gomodel.service | grep 'configuration reloaded' > /dev/null")
        assert node.succeed("systemctl show -P MainPID gomodel.service").strip() == pid

    start_all()

    with subtest("SQLite storage"):
        check_gateway(sqlite, 8080)
        sqlite.succeed("test -s /var/lib/gomodel/data/gomodel.db")
        sqlite.succeed("test -L /var/lib/gomodel/config/config.yaml")
        sqlite.succeed("gomodel --version | grep -F 'gomodel ${pkgs.gomodel.version}'")

    with subtest("Encryption at rest"):
        sqlite.succeed("journalctl -u gomodel.service | grep 'created the data key for encrypting secrets at rest' > /dev/null")
        # The key is a credential, not a value in the unit or the store.
        sqlite.fail("systemctl cat gomodel.service | grep test-encryption-key-not-for-production > /dev/null")

    with subtest("Prometheus metrics"):
        # Metrics are public: no master key on this request.
        metrics = sqlite.succeed("curl -sf http://127.0.0.1:8080/metrics")
        assert any(line.startswith("gomodel_") for line in metrics.splitlines()), metrics[:2000]

    with subtest("Kev selects a tier through its virtual model"):
        check_tier("Hello", "easy", "openai/mock-model")
        set_mock(kev_probability=0.95)
        check_tier("Hello", "hard", "adaptive-chat")
        assert kev_calls() == ["mock-kev", "mock-kev"], kev_calls()

    with subtest("Override headers, score fallback, and tier pins"):
        set_mock(kev_probability=0.05)
        session = {"X-Session-Id": "tier-test"}
        check_tier("Hello", "easy", "openai/mock-model", session)
        count = len(kev_calls())
        check_tier("Hello", "hard", "adaptive-chat", session, reasoning_effort="medium")
        check_tier("Hello", "easy", "openai/mock-model", {**session, "X-GoModel-Tier": "easy"})
        status, response, body = chat("smart-chat", "Hello", {**session, "X-GoModel-Smart-Routing": "off"})
        assert status == 200 and body["model"] == "mock-model", body
        assert "x-gomodel-pro-tier" not in response, response
        assert len(kev_calls()) == count, kev_calls()
        check_tier("Thanks", "hard", "adaptive-chat", session)

        set_mock(kev_probability=None)
        check_tier("Find the root cause", "hard", "adaptive-chat", min_score=4)
        # Without a session header, GoModel groups requests by their opening
        # turn. The header-less "Hello" session is pinned hard above.
        check_tier("Hello", "easy", "openai/mock-model", {"X-Session-Id": "fallback-easy"})

    with subtest("Adaptive routing retains a healthy pin and releases a cooling target"):
        session = {"X-Session-Id": "adaptive-test"}
        status, _, body = chat("adaptive-chat", "Hello", session)
        assert status == 200, body
        initial_model = body["model"]
        assert initial_model in ("mock-model", "mock-alt"), body
        status, _, body = chat("adaptive-chat", "Hello again", session)
        assert status == 200 and body["model"] == initial_model, body
        set_mock(rate_limited_model=initial_model)
        status, _, body = chat("adaptive-chat", "Continue", session)
        assert status == 429, body
        set_mock(rate_limited_model=None)
        status, _, body = chat("adaptive-chat", "Continue again", session)
        assert status == 200 and body["model"] != initial_model, body

        metrics = sqlite.succeed("curl -sf http://127.0.0.1:8080/metrics")
        assert "gomodel_pro_smartroute_" in metrics
        assert 'gomodel_pro_routing_session_affinity_total{outcome="released"} 1' in metrics

    with subtest("Routing admin view, dashboard switches, and routed request log entries"):
        view = json.loads(sqlite.succeed(f"curl -sf {AUTH} http://127.0.0.1:8080/admin/routing"))
        assert view["smart"]["registered"] and view["smart"]["enabled"], view["smart"]
        assert view["smart"]["routes"] == [
            {"alias": "smart-chat", "easy": "openai/mock-model", "hard": "adaptive-chat", "source": "nixos"}
        ], view["smart"]["routes"]
        assert view["adaptive"]["objective"] == "latency", view["adaptive"]
        pools = {vm["name"]: vm for vm in view["adaptive"]["virtual_models"]}
        assert len(pools["adaptive-chat"]["targets"]) == 2, pools
        settings = {s["key"]: s for s in view["settings"]}
        # NixOS sets the objective, so it is locked. It leaves the smart
        # routing switch to the dashboard.
        assert settings["routing.adaptive.objective"]["locked"], settings
        assert not settings["routing.smart.enabled"]["locked"], settings

        def put_setting(key, value):
            return sqlite.succeed(
                f"curl -s -o /dev/null -w '%{{http_code}}' -X PUT {AUTH} {JSON_HEADER} "
                f"-d {quote(json.dumps({'value': value}))} http://127.0.0.1:8080/admin/runtime/settings/{key}"
            ).strip()

        assert put_setting("routing.smart.enabled", "off") == "200"
        status, response, body = chat("smart-chat", "Hello", {"X-Session-Id": "switch-off"})
        assert "x-gomodel-pro-tier" not in response, response
        assert put_setting("routing.smart.enabled", "on") == "200"
        check_tier("Hello", "easy", "openai/mock-model", {"X-Session-Id": "switch-on"})
        assert put_setting("routing.adaptive.objective", "cost") != "200"

        # The request log keeps the smart-routing decision in the revision
        # detail of the list entries. The dashboard reads it from there.
        routed = []
        for _ in range(30):
            page = json.loads(sqlite.succeed(f"curl -sf {AUTH} 'http://127.0.0.1:8080/admin/request-logs?limit=100'"))
            routed = [
                revision["detail"]
                for entry in page["entries"]
                for revision in (entry.get("data") or {}).get("request_revisions") or []
                if revision.get("rewriter") == "smart-routing" and revision.get("detail")
            ]
            if routed:
                break
            time.sleep(1)
        assert routed, page
        assert {d["route"] for d in routed} == {"smart-chat"}, routed
        assert {d["tier"] for d in routed} == {"easy", "hard"}, routed
        assert all(d["source"] in ("kev", "score", "reasoning", "pin", "header") for d in routed), routed

    with subtest("PostgreSQL storage and Redis cache"):
        check_gateway(postgres, 8081)
        postgres.succeed("journalctl -u gomodel.service | grep 'storage configured' | grep postgresql > /dev/null")
        postgres.succeed("journalctl -u gomodel.service | grep 'using redis cache' > /dev/null")
        postgres.wait_until_succeeds(
            "sudo -u postgres psql -d gomodel -tAc \"select count(*) from information_schema.tables where table_schema = 'public'\" | grep -v '^0$' > /dev/null"
        )
        postgres.wait_until_succeeds("redis-cli -s /run/redis-gomodel/redis.sock --scan | grep . > /dev/null")
        postgres.fail("test -e /var/lib/gomodel/data/gomodel.db")

        # This node leaves metrics off. check_gateway waited for the port.
        metrics = postgres.succeed("curl -s http://127.0.0.1:8081/metrics")
        assert "gomodel_" not in metrics, metrics[:2000]

    with subtest("Firewall"):
        client.wait_until_succeeds("curl -sf http://sqlite:8080/health")
  '';
}
