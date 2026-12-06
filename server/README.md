# paperfeed, the Paper Feed server

`paperfeed` downloads new papers for the topics you configure, rates each one with the LLM
provider you choose, and publishes the result as static files in the
[catalog format](../docs/catalog-v1.md). The Android client downloads those files and ranks papers
on the device. The server never sees a reader's likes, history or ranking, and logs no request.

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

`papers.nix` configures the service. `settings` is [example-config.toml](example-config.toml)
written as Nix. It lands in the world-readable Nix store, so keys never go in it. Instead,
`credentials` names each key file, such as an agenix or sops-nix secret, and the provider reads it
as `$CREDENTIALS_DIRECTORY/<name>`:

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
readers. It holds the pre-shared key that encrypts every request from the app to the server.
Requests pass through a relay that Tailscale runs, or go direct when both networks allow it. The
relay sees both IP addresses and how much they send, but cannot read the requests.

The code survives restarts and upgrades. To replace it, for example after it leaked, make a new
key, then paste the new code on every reader's device. The old code stops working.

```sh
sudo systemctl stop paperfeed-tailcat
sudo rm /var/lib/private/paperfeed-tailcat/server.private.json
sudo systemctl start paperfeed-tailcat
```

### Serve over HTTPS instead

To publish the catalog on a domain, enable nginx. That turns Tailcat off unless you also set
`tailcat.enable = true`.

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

## Run without NixOS

Build the binary with Go or with Nix:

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

Another web server must follow symlinks, answer 404 for paths that start with a dot, and answer
the catalog's paths without a redirect, since the app follows none. Turn off its access log and
any error log that names client addresses, on plain HTTP as well as HTTPS, because readers are
promised that the server keeps no per-request data. In nginx, keep `open_file_cache` off, or it
can serve a file from a replaced catalog until the cache entry expires.

## Add a provider

Add a `[providers.<name>]` table for each provider and model, with the model ID your provider
lists. `default_provider`, or a topic's `provider`, chooses the table.

| Provider | `type` | `base_url` |
| --- | --- | --- |
| [OpenAI](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create) | `openai` | `https://api.openai.com/v1` |
| [OpenRouter](https://openrouter.ai/docs/api_reference/overview) | `openai` | `https://openrouter.ai/api/v1` |
| [Gemini API](https://ai.google.dev/gemini-api/docs/openai) | `openai` | `https://generativelanguage.googleapis.com/v1beta/openai` |
| Morph | `openai` | `https://api.morphllm.com/v1` |
| [Anthropic](https://platform.claude.com/docs/en/api/messages/create) | `anthropic` | `https://api.anthropic.com` |
| Ollama | `openai` | `http://127.0.0.1:11434/v1` |
| vLLM or another Chat Completions server | `openai` | Your server's API base URL |

For a hosted provider, keep the API key in a file only the service account can read, and send it
only over HTTPS. For example, on NixOS set `services.paperfeed.credentials.openrouter` to the
secret file's path and use this table:

```toml
[providers.router]
type = "openai"
base_url = "https://openrouter.ai/api/v1"
model = "<model ID from OpenRouter>"
api_key_file = "$CREDENTIALS_DIRECTORY/openrouter"
```

To test the provider and key, run `paperfeed check-config --config config.toml`, then
`paperfeed refresh --config config.toml`, and look for a positive `rated` count for the topic. A
topic with no new papers or a full daily quota finishes without contacting the provider.

## Add a topic

Add a `[[topics]]` table with one or more `[[topics.sources]]`.
[example-config.toml](example-config.toml) shows every key and source type.

## Develop

```sh
nix develop            # a shell with Go
cd server && go test ./...
nix flake check        # Go tests, plus NixOS VM tests that need KVM
```
