# Boots a NixOS VM with services.paperfeed as a fresh configuration leaves it, which reaches the
# catalog through Tailcat, and fetches the catalog through the tunnel. The VM has no internet, so
# the service cannot pick a relay region for its key, and the test checks that it says so. The
# test then gives it a key, and the tunnel runs over Tailcat's own DERP relay on localhost:
# TS_DEBUG_TAILCAT_LOCAL_DERP makes the server start one and put it in the pairing code.
{ lib, ... }:
{
  name = "paperfeed-tailcat";

  nodes.machine =
    { config, pkgs, ... }:
    {
      imports = [ ./module.nix ];

      services.paperfeed = {
        enable = true;
        settings = {
          providers.mock = {
            type = "openai";
            base_url = "http://127.0.0.1:9000/v1";
            model = "mock-1";
            api_key_file = "/dev/null";
          };
          topics = [
            {
              id = "ai-safety";
              name = "AI safety";
              description = "Alignment, interpretability, evaluations and red-teaming of AI systems.";
              sources = [
                {
                  type = "arxiv";
                  categories = [ "cs.LG" ];
                }
              ];
            }
          ];
        };
      };

      specialisation.relay.configuration.systemd.services.paperfeed-tailcat.environment.TS_DEBUG_TAILCAT_LOCAL_DERP =
        "1";

      environment.systemPackages = [
        config.services.paperfeed.tailcat.package
        pkgs.python3
      ];
    };

  testScript =
    { nodes, ... }:
    let
      cfg = nodes.machine.services.paperfeed;
    in
    ''
      import json

      assert "${lib.boolToString cfg.tailcat.enable}" == "true", "a fresh configuration does not enable Tailcat"
      assert "${lib.boolToString (cfg.serve.enable || cfg.nginx.enable)}" == "false"
      assert "${toString nodes.machine.networking.firewall.allowedTCPPorts}" == "", "the firewall opened a port"

      index = '{"schema": 1, "generatedAt": "2026-01-01T00:00:00Z", "name": "Tunnel Feed", "topics": []}'
      machine.wait_for_unit("paperfeed-catalog.socket")
      machine.succeed(
          "install -d -o paperfeed -g paperfeed /var/lib/paperfeed/public/v1"
          f" && echo '{index}' | install -o paperfeed -g paperfeed -m 0644 /dev/stdin /var/lib/paperfeed/public/v1/index.json"
      )
      machine.fail("ss -Htln | grep ':8080'")
      machine.succeed("systemd-run --unit=other-http -p DynamicUser=yes $(command -v python3) -m http.server 8080 --bind 127.0.0.1")
      machine.wait_for_open_port(8080, "127.0.0.1")

      with subtest("with no relay to reach, the service says why and makes no key"):
          machine.wait_until_succeeds("journalctl -u paperfeed-tailcat.service | grep -F 'Could not create the Tailcat key'")
          machine.fail("test -e /var/lib/private/paperfeed-tailcat/server.private.json")

      key = "/var/lib/private/paperfeed-tailcat/server.private.json"
      code = "/run/paperfeed-tailcat/code"

      with subtest("over a relay, the service serves with its key and writes the code where only root reads it"):
          machine.succeed("systemctl stop paperfeed-tailcat.service")
          machine.succeed(f"HOME=/root tailcat genkey --key={key} --region=derp.invalid > /dev/null")
          machine.succeed(f"chown --reference=/var/lib/private/paperfeed-tailcat {key}")
          machine.succeed("/run/current-system/specialisation/relay/bin/switch-to-configuration test")
          machine.succeed("systemctl restart paperfeed-tailcat.service")
          machine.wait_until_succeeds(f"test -s {code}")
          assert machine.succeed(f"stat -c %a {code} /run/paperfeed-tailcat /var/lib/private/paperfeed-tailcat {key}").split() == ["600", "700", "700", "600"]
          assert machine.succeed(f"stat -c %U {code}").strip() != "root"

      def fetch(path):
          pairing = machine.succeed(f"cat {code}").strip()
          request = f"GET {path} HTTP/1.0\\r\\nHost: paper-feed.invalid\\r\\n\\r\\n"
          reply = machine.succeed(f"printf '{request}' | HOME=/root timeout 60 tailcat --key=new --derpmap-url=none {pairing} 8080")
          return pairing, reply

      with subtest("the tunnel serves the catalog while another service owns TCP port 8080"):
          pairing, reply = fetch("/v1/index.json")
          assert reply.startswith("HTTP/1.0 200") or reply.startswith("HTTP/1.1 200"), reply
          assert json.loads(reply.split("\r\n\r\n", 1)[1])["name"] == "Tunnel Feed", reply
          assert pairing.startswith("tc"), "the code file holds no pairing code"

      with subtest("a restart keeps the key"):
          before = machine.succeed(f"sha256sum {key}")
          machine.succeed("systemctl restart paperfeed-tailcat.service")
          machine.wait_until_succeeds(f"test -s {code}")
          assert machine.succeed(f"sha256sum {key}") == before
          fetch("/v1/index.json")

      with subtest("no piece of the code is in any log, unit or process list"):
          text = machine.succeed("journalctl --no-pager -o cat; systemctl cat paperfeed-tailcat.service; systemctl show paperfeed-tailcat.service; ps -eo args")
          pieces = {pairing[i : i + 12] for i in range(2, len(pairing) - 11)}
          leaked = [piece for piece in pieces if piece in text]
          assert not leaked, f"pieces of the code leaked: {leaked}"

      with subtest("the tunnel reaches only the catalog port"):
          machine.succeed("systemd-run --unit=other -p DynamicUser=yes $(command -v python3) -m http.server 2222 --bind 127.0.0.1")
          machine.wait_for_open_port(2222, "127.0.0.1")
          reply = machine.execute(f"printf 'GET / HTTP/1.0\\r\\n\\r\\n' | HOME=/root timeout 30 tailcat --key=new --derpmap-url=none {pairing} 2222")[1]
          assert "HTTP/" not in reply, reply

      print(machine.succeed("systemd-analyze security paperfeed-tailcat.service --no-pager"))
    '';
}
