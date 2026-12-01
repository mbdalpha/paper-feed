# Boots a NixOS VM with services.paperfeed pointed at mock arXiv and LLM endpoints, runs a refresh,
# and checks what nginx and the built-in server publish, and what never gets logged. nginx runs
# with ACME and forceSSL; the ACME server is unreachable, so it serves the placeholder certificate.
# The VM starts with a plain v1 directory, as servers kept the catalog before generations, and
# both servers are read without pause while the refreshes switch generations.
{
  name = "paperfeed";

  nodes.machine =
    { config, pkgs, ... }:
    {
      imports = [ ./module.nix ];

      services.paperfeed = {
        enable = true;
        credentials.mock = "/run/keys/paperfeed-mock";
        serve.enable = true;
        nginx = {
          enable = true;
          virtualHost = "papers.test";
          enableACME = true;
          forceSSL = true;
        };
        settings = {
          server.name = "VM Feed";
          providers.mock = {
            type = "openai";
            base_url = "http://127.0.0.1:9000/v1";
            model = "mock-1";
            api_key_file = "$CREDENTIALS_DIRECTORY/mock";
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
                  base_url = "http://127.0.0.1:9000/api";
                }
              ];
            }
          ];
        };
      };

      systemd.services.mock-apis = {
        wantedBy = [ "multi-user.target" ];
        serviceConfig.ExecStart = "${pkgs.python3}/bin/python3 ${./vm-mock.py} /run/keys/paperfeed-mock";
      };

      security.acme = {
        acceptTerms = true;
        defaults.email = "admin@papers.test";
        defaults.server = "https://127.0.0.1:1/directory";
      };

      networking.hosts."127.0.0.1" = [ "papers.test" ];
      environment.systemPackages = [
        config.services.paperfeed.package
        pkgs.curl
        pkgs.python3
      ];
    };

  testScript = ''
    import hashlib
    import json

    machine.wait_for_unit("multi-user.target")
    machine.wait_for_unit("nginx.service")
    machine.wait_for_open_port(80)
    machine.wait_for_unit("paperfeed.service")
    machine.wait_for_open_port(8080)
    machine.wait_for_unit("mock-apis.service")
    machine.wait_for_open_port(9000)

    def pieces(text):
        """Every 6-character piece of text."""
        return {text[i : i + 6] for i in range(len(text) - 5)}

    def logs():
        return machine.succeed("journalctl --no-pager -o cat; cat /var/log/nginx/*.log 2>/dev/null || true")

    # A fresh random key, so the only copies are the key file and what systemd hands the service.
    # It shares no 6-character piece with the logs so far, so any piece found later leaked.
    machine.succeed("install -d -m 0700 /run/keys")
    for _ in range(10):
        machine.succeed("(umask 077; head -c 96 /dev/urandom | base64 -w0 | tr -dc A-Za-z0-9 | head -c 64 > /run/keys/paperfeed-mock)")
        key = machine.succeed("cat /run/keys/paperfeed-mock").strip()
        so_far = logs()
        if len(key) == 64 and not any(piece in so_far for piece in pieces(key)):
            break
    else:
        raise Exception("found no key unlike the logs")

    def published():
        index = json.loads(machine.succeed("cat /var/lib/paperfeed/public/v1/index.json"))
        return sum(day["count"] for day in index["topics"][0]["days"])

    # The catalog as servers kept it before generations: a plain v1 directory.
    machine.succeed(
        "install -d -o paperfeed -g paperfeed /var/lib/paperfeed/public/v1"
        " && echo '{\"schema\": 1, \"generatedAt\": \"2026-01-01T00:00:00Z\", \"name\": \"VM Feed\", \"topics\": []}'"
        " | install -o paperfeed -g paperfeed -m 0644 /dev/stdin /var/lib/paperfeed/public/v1/index.json"
    )
    machine.succeed("paperfeed validate /var/lib/paperfeed/public")
    servers = {"nginx": "https://papers.test", "serve": "http://127.0.0.1:8080"}
    for name, base in servers.items():
        machine.succeed(f"systemd-run --unit=watch-{name} $(command -v python3) ${./vm-watch.py} {base} /tmp/watch-{name}.log /tmp/watch-stop")

    with subtest("refresh publishes what it could rate"):
        # The mock refuses the first rating request, so one of the two batches fails.
        machine.succeed("systemctl start paperfeed-refresh.service")
        machine.succeed("paperfeed validate /var/lib/paperfeed/public")
        machine.succeed("test -L /var/lib/paperfeed/public/v1")
        first = published()
        assert 0 < first < 25, f"published {first} papers, want one batch of the 25"

    with subtest("a later refresh appends the papers the failed batch left"):
        machine.succeed("systemctl start paperfeed-refresh.service")
        machine.succeed("paperfeed validate /var/lib/paperfeed/public")
        assert published() == 25, f"published {published()} papers, want 25"

    with subtest("both servers served a whole catalog through every switch"):
        machine.succeed("touch /tmp/watch-stop")
        for name in servers:
            machine.wait_until_succeeds(f"grep -q '^reads=' /tmp/watch-{name}.log")
            report = machine.succeed(f"cat /tmp/watch-{name}.log")
            reads, problems = (int(part.split("=")[1]) for part in report.splitlines()[-1].split())
            assert reads > 0 and problems == 0, f"{name}:\n{report}"

    # The placeholder certificate is self-signed, hence -k.
    for name, base, curl in [("nginx", "https://papers.test", "curl -k"), ("built-in server", "http://127.0.0.1:8080", "curl")]:
        with subtest(f"{name} serves the index and the day file"):
            index_text = machine.succeed(f"{curl} -sf {base}/v1/index.json")
            index = json.loads(index_text)
            assert index["name"] == "VM Feed", index
            day = index["topics"][0]["days"][0]
            assert day["count"] > 0, day
            day_text = machine.succeed(f"{curl} -sf {base}/v1/{day['path']}")
            assert hashlib.sha256(day_text.encode()).hexdigest() == day["sha256"], "sha256 does not match the served day file"

            mirror = f"/tmp/served-{name.replace(' ', '-')}"
            machine.succeed(f"mkdir -p {mirror}/v1/topics/ai-safety")
            machine.succeed(f"{curl} -sf -o {mirror}/v1/index.json {base}/v1/index.json")
            machine.succeed(f"{curl} -sf -o {mirror}/v1/{day['path']} {base}/v1/{day['path']}")
            machine.succeed(f"paperfeed validate {mirror}")

            headers = machine.succeed(f"{curl} -sf -D - -o /dev/null {base}/v1/index.json").lower()
            assert "content-type: application/json; charset=utf-8" in headers, headers
            etag = next(line.split(":", 1)[1].strip() for line in headers.splitlines() if line.startswith("etag:"))
            status = machine.succeed(f"{curl} -s -o /dev/null -w '%{{http_code}}' -H 'If-None-Match: {etag}' {base}/v1/index.json")
            assert status == "304", f"revalidation gave {status}"
            gzipped = machine.succeed(f"{curl} -sf -D - -o /dev/null -H 'Accept-Encoding: gzip' {base}/v1/index.json").lower()
            assert "content-encoding: gzip" in gzipped, gzipped
            for hidden in ["/v1/missing.json", "/.generations/1/v1/index.json"]:
                machine.succeed(f"test \"$({curl} -s -o /dev/null -w '%{{http_code}}' {base}{hidden})\" = 404")

    with subtest("another refresh the same day changes nothing"):
        before = machine.succeed("sha256sum /var/lib/paperfeed/public/v1/index.json /var/lib/paperfeed/public/v1/topics/ai-safety/*.json")
        machine.succeed("systemctl start paperfeed-refresh.service")
        after = machine.succeed("sha256sum /var/lib/paperfeed/public/v1/index.json /var/lib/paperfeed/public/v1/topics/ai-safety/*.json")
        assert before == after, f"{before}\n!=\n{after}"

    with subtest("no piece of the key appears in any log, unit or config"):
        machine.succeed("journalctl -u paperfeed-refresh.service --no-pager | grep -F 'HTTP 401'")
        text = logs()
        leaked = [piece for piece in pieces(key) if piece in text]
        assert not leaked, f"the logs hold pieces of the key: {leaked}"
        config = machine.succeed("systemctl show -P ExecStart paperfeed-refresh.service | grep -o '/nix/store/[^ ;]*paperfeed.toml' | head -1").strip()
        machine.succeed(f"grep -F 'CREDENTIALS_DIRECTORY/mock' {config}")
        machine.fail(f"grep -F '{key}' {config} /etc/systemd/system/paperfeed*.service")

    with subtest("plain HTTP redirects to HTTPS, except the ACME challenge"):
        status = machine.succeed("curl -s -o /dev/null -w '%{http_code} %{redirect_url}' http://papers.test/v1/index.json")
        assert status == "301 https://papers.test/v1/index.json", status
        challenge = "/var/lib/acme/acme-challenge/.well-known/acme-challenge"
        machine.succeed(f"install -d -m 0755 {challenge} && echo probe-token > {challenge}/probe")
        assert machine.succeed("curl -sf http://papers.test/.well-known/acme-challenge/probe").strip() == "probe-token"

    with subtest("no request is logged: not over HTTPS, not a redirect, not a failed read"):
        # Requests come from an address used for nothing else, so any copy of it in a log is one.
        client = "192.0.2.77"
        machine.succeed(f"ip addr add {client}/32 dev lo")
        curl = f"curl -s -o /dev/null -w '%{{http_code}}' --resolve papers.test:80:{client} --resolve papers.test:443:{client}"
        day_path = json.loads(machine.succeed("cat /var/lib/paperfeed/public/v1/index.json"))["topics"][0]["days"][0]["path"]
        day_file = f"/var/lib/paperfeed/public/v1/{day_path}"
        assert machine.succeed(f"{curl} http://papers.test/v1/{day_path}") == "301"
        assert machine.succeed(f"{curl} -k https://papers.test/v1/{day_path}") == "200"
        assert machine.succeed(f"{curl} http://papers.test/.well-known/acme-challenge/probe") == "200"
        # Neither server can read the file now, so both hit their read-error path.
        machine.succeed(f"chmod 000 {day_file}")
        assert machine.succeed(f"{curl} -k https://papers.test/v1/{day_path}") == "403"
        assert machine.succeed(f"curl -s -o /dev/null -w '%{{http_code}}' http://127.0.0.1:8080/v1/{day_path}") == "500"
        machine.succeed(f"chmod 644 {day_file}")
        text = logs()
        for trace in [client, f"v1/{day_path}", "v1/index.json", "acme-challenge/probe"]:
            assert trace not in text, f"a log holds {trace!r}"

    with subtest("the units run hardened"):
        machine.succeed("test \"$(systemctl show -P User paperfeed.service)\" = paperfeed")
        print(machine.succeed("systemd-analyze security paperfeed.service paperfeed-refresh.service --no-pager"))
  '';
}
