# Catalog format, version 1

The contract between `server/` and `client/` is executable. Each folder in
[examples/conformance](examples/conformance) is a v1 catalog, and
[cases.json](examples/conformance/cases.json) says whether the server's validator accepts or
rejects it, and whether the client accepts it, rejects it or skips some of its papers. The Go
tests in `server/internal/catalog` and the client's `ConformanceTest` run every case. The types
are in [catalog.go](../server/internal/catalog/catalog.go).

Clients ignore unknown fields, so a server can add one within schema 1. Removing a field or
changing its meaning needs `schema: 2` under `v2/`. Paper and topic IDs never change, since
clients store them.

## Trust

- A server learns which topic files an IP address downloads, as for any static website, and the
  app version in the User-Agent. Clients send nothing else.
- PDFs come straight from the publisher. A client ignores a `pdfUrl` on the catalog's own host
  name, but that is a courtesy, not a guarantee. Another name for the same server, a publisher
  redirect back to it, or a link to another host the operator controls all get through. Readers
  trust the catalog's links, which suits a server they run themselves.
