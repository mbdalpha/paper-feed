# Catalog format, version 1

The server publishes a catalog as static JSON files. The client downloads them with plain
`GET` requests and does everything personal on the device. This file is the contract between
`server/` and `client/`. Both sides test against the files in `docs/examples/`.

## Privacy rules

- The client sends no account, device ID, cookie, query string or custom header except
  `User-Agent: PaperFeed/<version>`. Every request is a `GET` for a fixed path.
- The client never uploads likes, reading history, weights or subscriptions.
- The server keeps no per-request data. Its built-in HTTP server writes no access or error log
  for requests. The NixOS module turns off nginx access and error logging on both plain HTTP and
  HTTPS.
- Clients follow no redirect for catalog files. The exact URLs of `v1/index.json` and each day
  file must return their content directly, with no redirect from a CDN, a trailing-slash rewrite
  or `http://` to `https://`. The NixOS module redirects plain HTTP to HTTPS, so users enter the
  `https://` address.
- The only thing a server operator can infer is which topic files an IP address downloads, the
  same as for any static website.
- PDFs come straight from the publisher (`pdfUrl`), not through the server. A client ignores a
  `pdfUrl` whose host name equals the catalog's, comparing case-insensitively and ignoring a final
  dot. That check is a courtesy, not a guarantee: another name or address for the same server, a
  publisher redirect back to it, or a link to another host the operator controls all get through.
  Readers trust the catalog's links, which suits a server they run themselves.

## Layout

All paths are relative to the base URL the user enters in the app, for example
`https://papers.example.org/`.

| Path | Content |
| --- | --- |
| `v1/index.json` | The topics on this server and the day files each one has. |
| `v1/topics/<topic>/<date>.json` | The papers the server rated for one topic on one day. |

`<topic>` matches `^[a-z0-9][a-z0-9-]{0,63}$`. `<date>` is a UTC date, `YYYY-MM-DD`.

Responses are `application/json; charset=utf-8`. Servers should send an `ETag`, and clients may
send `If-None-Match`. Servers may gzip responses when the client sends `Accept-Encoding: gzip`.

## `v1/index.json`

```json
{
  "schema": 1,
  "generatedAt": "2026-11-29T06:12:44Z",
  "name": "Paper Feed",
  "topics": [
    {
      "id": "ai-safety",
      "name": "AI safety",
      "description": "Alignment, interpretability, evaluations and red-teaming of AI systems.",
      "days": [
        {
          "date": "2026-11-29",
          "path": "topics/ai-safety/2026-11-29.json",
          "count": 42,
          "sha256": "9f2c…"
        }
      ]
    }
  ]
}
```

- `schema` is the JSON number `1`. A client rejects any other value, including the string `"1"`,
  and shows the user an error.
- `topics` and each topic's `days` are arrays. A topic `id` appears once in `topics`, and a
  `date` appears once in a topic's `days`. Servers emit every field shown, with exactly that key
  name and JSON type. Clients require `id`, `days`, `date`, `path`, `count` and `sha256`, and
  reject the whole index when a topic or day entry breaks a rule, because dropping that entry
  would look like the day was removed.
- `count` is the length of the day file's `papers` array, including papers a client skips. A
  client rejects a day file whose array has a different length.
- `path` is relative to `v1/`. It has the form `topics/<topic>/<date>.json` for the same topic,
  with no `..` segment, query or fragment. Clients reject any other value.
- `days` is sorted newest first and covers at most the server's retention window, 30 days by
  default.
- `sha256` is the 64-character lowercase hex SHA-256 of the day file's bytes as served without
  compression. Clients reject uppercase. A client re-downloads a day file only when this value
  changes.
- A day file can change during its day, because the server can run more than once a day. After
  the day ends it never changes.
- A server publishes the index and the day files it lists together, in one step, so an index
  never lists bytes the server does not serve. A client holding an index fetched before a refresh
  can see a `sha256` mismatch for a day file that changed since.
- A day file that leaves the index stays downloadable for at least 24 hours.

## `v1/topics/<topic>/<date>.json`

```json
{
  "schema": 1,
  "topic": "ai-safety",
  "date": "2026-11-29",
  "papers": [
    {
      "id": "arxiv:2611.34776",
      "source": "arxiv",
      "title": "…",
      "abstract": "…",
      "authors": ["Hong Liu", "Rui Cen"],
      "categories": ["cs.CL", "cs.LG"],
      "published": "2026-11-25",
      "url": "https://arxiv.org/abs/2611.34776",
      "pdfUrl": "https://arxiv.org/pdf/2611.34776",
      "importance": 8,
      "tags": ["speculative decoding", "kv cache"],
      "why": "One sentence on why this paper matters to the topic.",
      "signals": { "hfUpvotes": 12 }
    }
  ]
}
```

Top-level fields: `schema` is the number `1`, and `papers` is an array. `topic` and `date` must
equal the index entry that points to the file. A client rejects a file where any of these fail.
Servers emit every paper field below with its exact key name, `signals` excepted. Clients are
more lenient with papers: they skip a single paper they cannot use, keep the rest, and may fill in
or normalize optional data such as tags.

Paper fields:

| Field | Type | Rules |
| --- | --- | --- |
| `id` | string | `<source>:<source id>`, stable forever. arXiv IDs carry no version suffix. A paper that is on arXiv always uses its `arxiv:` ID, even when another source such as Hugging Face or OpenAlex found it, so copies merge. |
| `source` | string | The ID's namespace: `arxiv`, `biorxiv`, `medrxiv` or `openalex`. Clients accept unknown values. |
| `title`, `abstract` | string | Plain text with whitespace collapsed. `abstract` may be empty. |
| `authors` | string[] | In paper order. May be empty. |
| `categories` | string[] | Source categories, such as arXiv categories. May be empty. |
| `published` | string | `YYYY-MM-DD`, the source's publication or submission date. |
| `url` | string | A landing page a browser can open. |
| `pdfUrl` | string or null | An open-access PDF, or `null` when none is known. |
| `importance` | integer | 1 to 10. How much the paper matters to readers of this topic. It is the same for every reader. |
| `tags` | string[] | 1 to 8 short lowercase tags. |
| `why` | string | One sentence. |
| `signals` | object | Optional numbers from sources, such as `hfUpvotes`. Clients ignore unknown keys. |

A paper appears in at most one day file per topic, the first day the server rated it for that
topic. The same paper can appear in several topics with a different `importance` and `tags` in
each.

Clients must ignore unknown fields everywhere, so the server can add fields without a new
schema version. Removing a field or changing its meaning requires `schema: 2` under `v2/`.

## Client behavior

1. Download `v1/index.json`.
2. For each subscribed topic, download every listed day file whose `sha256` differs from the
   copy already stored. If a listed day file returns `404` or has a different hash, download the
   index again once and retry.
3. Apply a topic's downloads only once every changed day file of that topic has arrived. A topic
   that meets an error changes nothing on the device, and other topics still apply. An index
   error changes nothing. A sync that runs out of time may add day files the device did not
   hold, and replaces or removes nothing in a topic it did not finish.
   A paper in two topics can therefore carry a new rating from a topic that applied and an older
   rating from one that failed. Its shared details, such as the title, come from the last day
   file applied. A client never removes a topic the user is subscribed to when it prunes.
4. Merge papers by `id`. The paper's topics are every topic file it appeared in.
5. Rank on the device. The server's `importance` is one input. The user's own engagement
   decides the rest.
