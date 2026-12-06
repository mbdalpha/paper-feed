# Architecture

Paper Feed is a monorepo with two programs.

| Folder | Program | Runs on |
| --- | --- | --- |
| `server/` | `paperfeed`, a Go service that collects papers, rates them with an LLM and publishes a static catalog | A NixOS server, through the module in `flake.nix` |
| `client/` | The Android reader | The reader's own device, such as a Boox Note Air |

The contract between them is [catalog-v1.md](catalog-v1.md).

## Split of responsibility

The server does the work that is the same for every reader:
- fetching sources;
- choosing candidates;
- rating each paper's importance to a topic;
- tagging;
- publishing.

It never sees a reader's likes, reading history or ranking.

The client does everything personal:
- topic subscriptions;
- the For You ranking (engagement weights, the seen penalty, and the 42/40/18 pick);
- likes;
- reading progress;
- the PDF cache.

## Server

- **Config.** One TOML file. The NixOS module writes it from `services.paperfeed.settings`. It
  names LLM providers, topics and each topic's sources. API keys are never in the file: each
  provider names an `api_key_file`, which the NixOS module fills through systemd credentials.
- **LLM providers.**
  - `openai` speaks the OpenAI chat completions API, so it covers Morph, OpenAI, OpenRouter, vLLM
    and Ollama through `base_url`.
  - `anthropic` speaks the Anthropic Messages API.
  - Each topic picks a provider by name, or uses the default.
- **Sources.** `arxiv` takes categories and an optional query. `biorxiv` and `medrxiv` take
  categories. `openalex` takes a search or filter and covers journals in any field.
  `huggingface-daily` returns ML papers only. Every source's endpoint can be overridden, which is
  how tests run offline.
- **Topics.** Each topic has an `id`, a `name`, and a `description` the LLM rates against. It
  also has its sources and a daily rating cap. Topics are how a reader chooses what to download.
  Tags are finer-grained and drive the on-device ranking.
- **Pipeline per topic.**
  1. Fetch candidates from the topic's sources. Fields that break the contract are cleaned, and a
     candidate that still breaks it is dropped.
  2. Drop papers already published for the topic.
  3. Screen the candidates down to the daily cap: keyword hits when the topic lists keywords,
     otherwise one cheap LLM pass over titles.
  4. Rate the survivors in batches.
  5. Once every topic has run, build the whole catalog as a new generation, check it with the
     validator, and switch `v1` to it in one rename. A topic that failed, or whose days fail the
     validator, keeps its live days that pass it. Healthy topics always publish.
- **Running.** `paperfeed refresh` runs the pipeline once. `paperfeed serve` serves the catalog
  directory. On NixOS a systemd timer runs `refresh`. By default `serve` listens on loopback, and
  Tailcat forwards TCP port 8080 to it, so readers connect with a pairing code. nginx can publish
  the directory on a domain instead.
- **State.** All state lives in the state directory as JSON files: what has been published and
  rated per topic, the retry counts and the daily LLM request budget. The published catalog lives
  as generations under `public_dir/.generations/`, with `v1` a symlink to the live one. A replaced
  generation is deleted 24 hours after the switch.

## Client

- The user pastes the server's Tailcat pairing code, or enters its URL, and picks topics on
  first launch. Both can be changed later in Settings.
- With a pairing code, catalog requests go through a Tailcat client that runs inside the app:
  the Go library in `client/tunnel`, bound with gomobile. A refresh opens one tunnel for all its
  requests and closes it when the refresh ends. PDFs always come straight from the publisher.
- A refresh downloads the index and changed day files. It runs as the existing single
  WorkManager job, and a run takes seconds instead of minutes.
- Ranking, the feed, the reader, the PDF cache and the e-ink UI are unchanged.
- The APK holds no API key.
