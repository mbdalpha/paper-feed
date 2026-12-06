# Paper Feed

Paper Feed is a daily paper reader for e-ink Android devices, split into two programs that share
one contract.

- `server/` collects new papers for the topics its owner configures, rates each one with the LLM
  provider the owner chooses, and publishes a static catalog. It runs on NixOS through the module
  in `flake.nix`, and readers reach it with one Tailcat pairing code, or over HTTPS.
- `client/` is the Android reader. It downloads the catalog for the topics you pick and ranks
  papers on the device. Your likes, reading history and ranking never leave it.

The server does the work that is the same for every reader, and the client does everything
personal. [docs/catalog-v1.md](docs/catalog-v1.md) is the contract between them.
