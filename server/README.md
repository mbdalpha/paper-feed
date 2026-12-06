# paperfeed, the Paper Feed server

`paperfeed` downloads new papers for the topics you configure, rates each one with the LLM
provider you choose, and publishes the result as static JSON files in the format of
[catalog-v1.md](../docs/catalog-v1.md). The Android client downloads those files and ranks papers
on the device. The server never sees a reader's likes, history or ranking.

| Command | What it does |
| --- | --- |
| `paperfeed refresh --config FILE` | Runs every topic once: fetch, screen, rate, publish, prune. |
| `paperfeed serve --config FILE` | Serves the catalog with ETags and gzip. It logs no requests. |
| `paperfeed check-config --config FILE` | Checks the config. It reads no key file. |
| `paperfeed validate [--config FILE] [DIR]` | Checks a catalog against the contract. |

[example-config.toml](example-config.toml) documents every config key.

## Deploy on NixOS

Add the flake as an input and import its module:

```nix
{
  inputs.paper-feed.url = "github:mbdalpha/paper-feed";

  outputs = { nixpkgs, paper-feed, ... }: {
    nixosConfigurations.papers = nixpkgs.lib.nixosSystem {
      system = "x86_64-linux";
      modules = [ paper-feed.nixosModules.default ./papers.nix ];
    };
  };
}
```

`papers.nix` configures the service. `settings` is the TOML config written as Nix. Keys never go
in `settings`, because that file lands in the world-readable Nix store. Instead, `credentials`
maps a name to a key file, systemd loads the file with `LoadCredential=`, and the provider reads
it as `$CREDENTIALS_DIRECTORY/<name>`. The path can come from agenix or sops-nix:

```nix
{ config, ... }:
{
  age.secrets.morph.file = ./secrets/morph.age;

  services.paperfeed = {
    enable = true;
    credentials.morph = config.age.secrets.morph.path;  # or config.sops.secrets.morph.path
    refreshSchedule = "*-*-* 05:00:00 UTC";

    settings = {
      server.name = "Example Papers";
      default_provider = "morph";
      providers.morph = {
        type = "openai";
        base_url = "https://api.morphllm.com/v1";
        model = "morph-dsv41flash";
        api_key_file = "$CREDENTIALS_DIRECTORY/morph";
      };
      topics = [
        {
          id = "ai-safety";
          name = "AI safety";
          description = "Alignment, interpretability, evaluations and red-teaming of AI systems.";
          max_per_day = 60;
          sources = [
            { type = "arxiv"; categories = [ "cs.LG" "cs.CL" "cs.AI" ]; }
            { type = "huggingface-daily"; }
          ];
        }
      ];
    };
  };
}
```

### Connect a reader with a pairing code

With this configuration, readers reach the catalog through
[Tailcat](https://github.com/tailscale/tailcat). The server needs no open port, domain or
certificate, and the reader needs no VPN or account.

1. After applying the NixOS configuration, generate the first catalog and print the pairing code.

	```sh
	sudo systemctl start paperfeed-refresh
	sudo cat /run/paperfeed-tailcat/code
	```

2. Copy the code privately to the reader's device.
3. In the app, tap **Settings** and paste the code.
4. Tap **Load topics**, pick topics, and tap **Save**.

The code is a bearer secret. Anyone who has it can read the catalog, so share it only with your
readers. It holds the server's Tailcat address and the WireGuard pre-shared key of the tunnel,
which encrypts every request from the app to the server. Requests pass through a relay that
Tailscale runs, or go direct when both networks allow it. The relay sees both IP addresses and
how much they send, but cannot read the requests. The tunnel forwards only TCP port 8080, to the
built-in server on loopback, and offers no shell, file or network access.

The code stays the same across restarts and upgrades, because the service keeps its key in
`/var/lib/private/paperfeed-tailcat`. To replace the code, for example after it leaked, make a
new key:

```sh
sudo systemctl stop paperfeed-tailcat
sudo rm /var/lib/private/paperfeed-tailcat/server.private.json
sudo systemctl start paperfeed-tailcat
```

Then paste the new code on every reader's device. The old code stops working.

### Serve over HTTPS instead

To publish the catalog on a domain, enable nginx. Setting `nginx.enable` or `serve.enable`
turns Tailcat off unless you set `tailcat.enable = true`:

```nix
{
  services.paperfeed = {
    nginx = {
      enable = true;
      virtualHost = "papers.example.org";
      enableACME = true;
      forceSSL = true;
    };
    openFirewall = true;
  };

  security.acme = {
    acceptTerms = true;
    defaults.email = "admin@example.org";
  };
}
```

Readers then enter `https://papers.example.org/` in the app.

What the module sets up:

- `paperfeed-refresh.service`, a oneshot that a timer starts on `refreshSchedule` (default
  `daily`), up to 30 minutes late at random, and at boot when a run was missed. Run it now with
  `systemctl start paperfeed-refresh`.
- State in `/var/lib/paperfeed` and the catalog in `/var/lib/paperfeed/public`, owned by a
  dedicated `paperfeed` user. Both units run with `ProtectSystem=strict`, no capabilities and a
  system call filter.
- With `tailcat.enable`, the default unless the configuration sets `nginx.enable` or
  `serve.enable`, `paperfeed-tailcat.service` runs Tailcat 0.8.0 as a dynamic user with its own
  private state directory. At its first start it creates its key, which needs the network to
  pick the nearest relay. It writes the pairing code to `/run/paperfeed-tailcat/code`, which only
  root can read, and sends none of Tailcat's output to the journal, since that output holds the
  code. It forwards TCP port 8080 to `serve.listen` and starts `paperfeed.service`. The firewall
  stays closed.
- With `nginx.enable`, a virtual host rooted at the catalog that logs nothing about a request:
  `access_log off` and `error_log /dev/null`, since every nginx error line about a request names
  the client's address and the path. `enableACME` is the usual option. `forceSSL` redirects plain
  HTTP to HTTPS from the same server block, so plain HTTP is not logged either and the ACME
  challenge still answers on port 80; the module does not pass it to the virtual host's own
  `forceSSL`, whose separate port-80 block would log every request.
- With `serve.enable` or `tailcat.enable`, `paperfeed.service` serves the catalog on
  `serve.listen` (default `127.0.0.1:8080`), for Tailcat or a reverse proxy you run yourself.
- The system build runs `paperfeed check-config`, so a broken config fails `nixos-rebuild`
  instead of the next refresh.

## Run without NixOS

Build the binary with Go 1.26 or with Nix:

```sh
cd server && go build -o paperfeed ./cmd/paperfeed
# or
nix build github:mbdalpha/paper-feed#paperfeed
```

Copy `example-config.toml`, set `state_dir`, and point each `api_key_file` at a file only the
service user can read. Then:

```sh
paperfeed check-config --config config.toml
paperfeed refresh --config config.toml   # once a day, from cron or a systemd timer
paperfeed serve --config config.toml     # or serve <public_dir> with any static web server
```

To connect over Tailcat on another Linux distribution, install Tailcat 0.8.0 or later and
leave Paper Feed listening on `127.0.0.1:8080`. Run these commands as the account that will
run Tailcat, so it can keep the same key across restarts. [Tailcat releases](https://github.com/tailscale/tailcat/releases)

```sh
tailcat genkey --key=paperfeed --fixed-region
tailcat serve --key=paperfeed 8080:127.0.0.1:8080
```

Run `genkey` once. Copy the pairing code privately to the reader and paste it into Settings.

A refresh holds a lock in `state_dir`, so overlapping runs cannot interleave. It builds the whole
catalog anew under `public_dir/.generations/` and, once that passes the validator, switches the
`public_dir/v1` symlink to it in one step, so readers never see half a refresh. A replaced
generation stays on disk for a day. A refresh exits non-zero when a topic failed; that topic keeps
the days of its live index that still pass the validator and fall within retention, and the other
topics are still published. If you serve the catalog with another web server, let it follow
symlinks, answer 404 for paths that start with a dot, and turn off its access log and any error log
that names client addresses, on plain HTTP as well as HTTPS: the contract promises readers that the
server keeps no per-request data. nginx's `open_file_cache` is off by default, and the module sets
nothing for it, but a server block inherits it from an `http`-level setting. It caches open files by
path, so with it on nginx may serve a file from the replaced generation until the cache entry
expires (`open_file_cache_valid`, 60 seconds by default).

A plain `public_dir/v1` directory from before generations is migrated by the first refresh. Only
the day files its index lists carry over; a file it had already left out of the index is dropped
then rather than kept for the rest of its day of grace.

## Add a provider

Add a `[providers.<name>]` table for each provider and model you want to use. Copy the model ID
from your provider. Paper Feed passes it through to the provider and expects a non-streaming
text response. Set `default_provider` at the top of the file, or set `provider = "<name>"` in
each topic to choose a different table.

| Provider | `type` | `base_url` |
| --- | --- | --- |
| [OpenAI](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create) | `openai` | `https://api.openai.com/v1` |
| [OpenRouter](https://openrouter.ai/docs/api_reference/overview) | `openai` | `https://openrouter.ai/api/v1` |
| [Gemini API](https://ai.google.dev/gemini-api/docs/openai) | `openai` | `https://generativelanguage.googleapis.com/v1beta/openai` |
| Morph | `openai` | `https://api.morphllm.com/v1` |
| [Anthropic](https://platform.claude.com/docs/en/api/messages/create) | `anthropic` | `https://api.anthropic.com` (default) |
| Ollama | `openai` | `http://127.0.0.1:11434/v1` |
| vLLM or another Chat Completions server | `openai` | Your server's API base URL |

For hosted providers, put your API key in a file readable only by the service account. Set
`api_key_file` to that file's path. For example, on NixOS set
`services.paperfeed.credentials.openrouter` to the secret file's path and use this provider table:

```toml
[providers.router]
type = "openai"
base_url = "https://openrouter.ai/api/v1"
model = "<model ID from OpenRouter>"
api_key_file = "$CREDENTIALS_DIRECTORY/openrouter"
```

For a keyless local server, omit `api_key_file`. `params` adds model-specific request fields
and `max_concurrency` caps requests in flight across all topics using the table. Use HTTPS
for API keys sent off-machine. Run `paperfeed check-config --config config.toml` to check the
settings, then `paperfeed refresh --config config.toml` to test the provider and key. Look for
a positive `rated` count for the topic using that provider. A topic with no new papers or a full
daily quota can finish without contacting the provider.

## Add a topic

Add a `[[topics]]` table with an `id` (it never changes, since clients store it), a `name`, a
`description` the LLM rates against, and one or more `[[topics.sources]]`:

| Source | Takes | Notes |
| --- | --- | --- |
| `arxiv` | `categories`, `query`, `lookback_days` | Requests 3 seconds apart, as arXiv asks. |
| `biorxiv`, `medrxiv` | `categories`, `lookback_days` | First versions only. Requests 1 second apart by default. |
| `openalex` | `search`, `filter`, `open_access`, `mailto`, `api_key_file`, `lookback_days` | Journals in any field. Open access by default. Without a key, one page of 100 works. Requests 1 second apart by default. An arXiv preprint keeps its `arxiv:` id. |
| `huggingface-daily` | nothing | ArXiv papers with upvotes. ML only. |

Every source takes `base_url`, which replaces its endpoint. Requests to one API are spaced
across all topics and retries, and the `[pacing]` table sets the gap for OpenAlex and
api.biorxiv.org. Each refresh rates at most `max_per_day` papers per topic. `keywords` keeps
only papers that mention one. Without keywords, one cheap LLM pass over the titles of the 1,000
newest candidates picks the most relevant, and `screening = "none"` takes the newest. A topic's
id must match `^[a-z0-9][a-z0-9-]{0,63}$`.

`max_llm_requests_per_day` (default 50) caps what a topic can spend: every LLM request counts
against it, screening and rating, retries included. Each request is written to `state_dir`
before it is sent, so a crash or another run the same UTC day cannot send it again. When the
budget runs out, the topic publishes what it already rated and reports the rest as failed until
the next UTC day.

## Develop

```sh
nix develop            # a shell with Go
cd server && go test ./...
nix flake check        # Go tests, plus a NixOS VM test that needs KVM
```

The VM test, [nix/vm-test.nix](../nix/vm-test.nix), boots the module against mock arXiv and
LLM endpoints. It checks the catalog nginx and the built-in server publish, that no piece of the
key reaches a log, and that no request does either: not over HTTPS, not a plain-HTTP redirect,
not a file neither server can read.
